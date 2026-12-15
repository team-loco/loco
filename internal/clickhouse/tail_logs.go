package clickhouse

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	tailBlockKey   = "concat(_partition_id, '/', toString(_block_number))"
	tailSeenParam  = "tail_seen"
	tailBelowParam = "tail_below"
	tailJoin       = "LEFT JOIN (SELECT position.1 AS tail_block, position.2 AS tail_offset, 1 AS tail_found " +
		"FROM (SELECT arrayJoin(tail_positions) AS position) AS block_rows) AS delivered ON " +
		tailBlockKey + " = tail_block"
	tailNotDelivered = "_block_number >= tail_below[_partition_id] AND " +
		"(coalesce(tail_found, 0) = 0 OR _block_offset > tail_offset)"
	tailOrder = "ORDER BY _partition_id ASC, _block_number ASC, _block_offset ASC"

	// tailSettleWindow is how long after a block becomes visible a lower-numbered block of its
	// partition can still appear. Plain MergeTree numbers and commits a block under one lock; a
	// replicated table commits a block within this window of numbering it.
	tailSettleWindow = 10 * time.Second
	// tailMaxOpenBlocks caps the blocks a cursor lists one by one.
	tailMaxOpenBlocks = 1024
	// tailMaxPartitionID bounds a decoded partition ID; otel_logs partitions are YYYYMMDD.
	tailMaxPartitionID = 64
)

var tailSelect = "WITH JSONExtractKeysAndValues({" + tailSeenParam + ":String}, 'UInt64') AS tail_positions, " +
	"JSONExtract({" + tailBelowParam + ":String}, 'Map(String, UInt64)') AS tail_below " + logSelect

// TailLogCursor names every row a tail of one query has delivered since Start. Per partition, every
// row in a block numbered below a watermark is delivered, and each block at or above it lists its
// last delivered offset. Blocks move under the watermark once tailSettleWindow has passed since a
// poll delivered a higher block, or all at once when more than tailMaxOpenBlocks are listed.
type TailLogCursor struct {
	Start      time.Time
	partitions map[string]*tailPartition
}

type TailLogPage struct {
	Entries   []*observabilityv1.LogEntry
	More      bool
	positions []partPosition
}

func NewTailLogCursor(start time.Time) *TailLogCursor {
	return &TailLogCursor{Start: start, partitions: map[string]*tailPartition{}}
}

// QueryTailLogPage reads the next page of q's rows the cursor has not delivered.
func (c *Client) QueryTailLogPage(ctx context.Context, q LogQuery, cursor *TailLogCursor) (TailLogPage, error) {
	query, parameters, err := buildTailLogQuery(q, c.queryTimeout, cursor)
	if err != nil {
		return TailLogPage{}, err
	}
	ctx = ch.Context(ctx, ch.WithParameters(parameters))
	page, err := c.queryLogPage(ctx, "QueryTailLogs", query, nil, q.Limit)
	if err != nil {
		return TailLogPage{}, err
	}
	return TailLogPage{Entries: page.entries, More: page.nextCursor != "", positions: page.positions}, nil
}

// Advance records a page's rows as delivered.
func (c *TailLogCursor) Advance(page TailLogPage) {
	for _, position := range page.positions {
		partition := c.partitions[position.partitionID]
		if partition == nil {
			partition = &tailPartition{blocks: map[uint64]uint64{}}
			c.partitions[position.partitionID] = partition
		}
		partition.blocks[position.blockNumber] = position.blockOffset
	}
	if c.openBlocks() > tailMaxOpenBlocks {
		for _, partition := range c.partitions {
			if len(partition.blocks) > 0 {
				partition.closeBelow(partition.highest())
			}
		}
	}
}

// Settle runs after a poll that started at started, read every row it could see, and finished at
// finished. A block delivered by finished was visible then, so every lower block of its partition
// is visible tailSettleWindow later, and a poll starting after that has delivered them.
func (c *TailLogCursor) Settle(started, finished time.Time) {
	for _, partition := range c.partitions {
		if !partition.pendingAt.IsZero() && started.Sub(partition.pendingAt) >= tailSettleWindow {
			partition.closeBelow(partition.pending + 1)
			partition.pendingAt = time.Time{}
		}
		if partition.pendingAt.IsZero() && len(partition.blocks) > 0 {
			partition.pending, partition.pendingAt = partition.highest(), finished
		}
	}
}

// Encode is the cursor as an opaque, URL-safe string.
func (c *TailLogCursor) Encode() string {
	data := binary.AppendVarint(nil, c.Start.UnixNano())
	data = binary.AppendUvarint(data, uint64(len(c.partitions)))
	for _, id := range slices.Sorted(maps.Keys(c.partitions)) {
		partition := c.partitions[id]
		data = binary.AppendUvarint(data, uint64(len(id)))
		data = append(data, id...)
		data = binary.AppendUvarint(data, partition.below)
		data = binary.AppendUvarint(data, partition.pending)
		var pendingAt int64
		if !partition.pendingAt.IsZero() {
			pendingAt = partition.pendingAt.UnixMilli()
		}
		data = binary.AppendVarint(data, pendingAt)
		data = binary.AppendUvarint(data, uint64(len(partition.blocks)))
		previous := partition.below
		for _, block := range slices.Sorted(maps.Keys(partition.blocks)) {
			data = binary.AppendUvarint(data, block-previous)
			data = binary.AppendUvarint(data, partition.blocks[block])
			previous = block
		}
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

// DecodeTailLogCursor reads a cursor Encode wrote, or returns ErrInvalidLogCursor.
func DecodeTailLogCursor(value string) (*TailLogCursor, error) {
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrInvalidLogCursor
	}
	r := cursorReader{data: data}
	cursor := NewTailLogCursor(time.Unix(0, r.varint()))
	for range r.count() {
		id := r.bytes(tailMaxPartitionID)
		partition := &tailPartition{below: r.uvarint(), pending: r.uvarint(), blocks: map[uint64]uint64{}}
		if pendingAt := r.varint(); pendingAt != 0 {
			partition.pendingAt = time.UnixMilli(pendingAt)
		}
		block := partition.below
		for i := range r.count() {
			delta := r.uvarint()
			if (i > 0 && delta == 0) || block+delta < block {
				return nil, ErrInvalidLogCursor
			}
			block += delta
			partition.blocks[block] = r.uvarint()
		}
		if _, duplicate := cursor.partitions[id]; duplicate || r.err != nil {
			return nil, ErrInvalidLogCursor
		}
		cursor.partitions[id] = partition
	}
	if r.err != nil || len(r.data) > 0 || cursor.openBlocks() > tailMaxOpenBlocks {
		return nil, ErrInvalidLogCursor
	}
	return cursor, nil
}

type tailPartition struct {
	below  uint64
	blocks map[uint64]uint64
	// pending is the highest block delivered as of pendingAt; a zero pendingAt means none.
	pending   uint64
	pendingAt time.Time
}

func (p *tailPartition) highest() uint64 {
	return slices.Max(slices.Collect(maps.Keys(p.blocks)))
}

func (p *tailPartition) closeBelow(block uint64) {
	p.below = max(p.below, block)
	maps.DeleteFunc(p.blocks, func(number, _ uint64) bool { return number < p.below })
}

func (c *TailLogCursor) openBlocks() int {
	var open int
	for _, partition := range c.partitions {
		open += len(partition.blocks)
	}
	return open
}

// cursorReader reads varints until the first error, after which every read returns zero.
type cursorReader struct {
	data []byte
	err  error
}

func (r *cursorReader) uvarint() uint64 {
	value, n := binary.Uvarint(r.data)
	if n <= 0 {
		r.fail()
		return 0
	}
	r.data = r.data[n:]
	return value
}

func (r *cursorReader) varint() int64 {
	value, n := binary.Varint(r.data)
	if n <= 0 {
		r.fail()
		return 0
	}
	r.data = r.data[n:]
	return value
}

// count reads a length no larger than the bytes left, so a forged length cannot drive allocation.
func (r *cursorReader) count() uint64 {
	n := r.uvarint()
	if n > uint64(len(r.data)) {
		r.fail()
		return 0
	}
	return n
}

func (r *cursorReader) bytes(limit uint64) string {
	n := r.count()
	if n == 0 || n > limit {
		r.fail()
		return ""
	}
	value := string(r.data[:n])
	r.data = r.data[n:]
	return value
}

func (r *cursorReader) fail() {
	r.err, r.data = ErrInvalidLogCursor, nil
}

type namedBinder struct{ parameters ch.Parameters }

func (b namedBinder) add(value, format string) string {
	name := fmt.Sprintf("tail_arg_%d", len(b.parameters))
	b.parameters[name] = value
	return fmt.Sprintf(format, name)
}

func (b namedBinder) str(value string) string { return b.add(value, "{%s:String}") }

func (b namedBinder) float(value float64) string {
	return b.add(strconv.FormatFloat(value, 'g', -1, 64), "{%s:Float64}")
}

func (b namedBinder) num(value int64) string {
	return b.add(strconv.FormatInt(value, 10), "{%s:Int64}")
}

func buildTailLogQuery(q LogQuery, queryTimeout time.Duration, cursor *TailLogCursor) (string, ch.Parameters, error) {
	seen := map[string]uint64{}
	below := map[string]uint64{}
	for id, partition := range cursor.partitions {
		below[id] = partition.below
		for block, offset := range partition.blocks {
			seen[id+"/"+strconv.FormatUint(block, 10)] = offset
		}
	}
	seenJSON, err := json.Marshal(seen)
	if err != nil {
		return "", nil, fmt.Errorf("encode tail positions: %w", err)
	}
	belowJSON, err := json.Marshal(below)
	if err != nil {
		return "", nil, fmt.Errorf("encode tail watermarks: %w", err)
	}
	b := namedBinder{parameters: ch.Parameters{tailSeenParam: string(seenJSON), tailBelowParam: string(belowJSON)}}
	whereParts := append(logFilters(q, b), tailNotDelivered)
	query := strings.Join([]string{
		tailSelect,
		tailJoin,
		"WHERE " + strings.Join(whereParts, " AND "),
		tailOrder,
		"LIMIT " + b.num(int64(q.Limit)+pageLookahead),
		fmt.Sprintf("SETTINGS max_execution_time = %d, join_algorithm = 'hash'", int(queryTimeout.Seconds())),
	}, " ")
	return query, b.parameters, nil
}
