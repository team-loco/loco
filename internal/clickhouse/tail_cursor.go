package clickhouse

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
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
	// tailWith names the cursor's delivered blocks and watermarks for tailJoin and tailNotDelivered.
	tailWith = "WITH JSONExtractKeysAndValues({" + tailSeenParam + ":String}, 'UInt64') AS tail_positions, " +
		"JSONExtract({" + tailBelowParam + ":String}, 'Map(String, UInt64)') AS tail_below "

	// tailSettleWindow is how long after a block becomes visible a lower-numbered block of its
	// partition can still appear. Plain MergeTree numbers and commits a block under one lock; a
	// replicated table commits a block within this window of numbering it.
	tailSettleWindow = 10 * time.Second
	// tailLateness is how long before it becomes visible a row can be stamped and still reach a
	// tail that has read past its timestamp. It covers OTLP exporters retrying a batch.
	tailLateness = 15 * time.Minute
	// tailMaxOpenBlocks caps the blocks a cursor lists one by one.
	tailMaxOpenBlocks = 1024
	// tailMaxPartitions caps a cursor's date partitions: a year of retention and some spare.
	tailMaxPartitions = 400
	// tailMaxPartitionID bounds a decoded partition ID; otel_logs and otel_traces partitions are YYYYMMDD.
	tailMaxPartitionID = 64
	// tailMaxCursorBytes matches the cursor's limit in TailLogsParams and TailTracesRequest.
	tailMaxCursorBytes = 131072
	// tailPartitionLayout formats a day the way the toDate(Timestamp) partition IDs of otel_logs and
	// otel_traces do.
	tailPartitionLayout = "20060102"
)

// TailCursor names every row of one table, otel_logs or otel_traces, a tail of one query has
// delivered since Start. It assumes the table has one block numbering per partition, so not
// independent shards.
//
// Per partition, every row in a block numbered below a watermark is delivered, and each block at or
// above it lists its last delivered offset. Blocks move under the watermark once tailSettleWindow
// has passed since a poll delivered a higher block, or all at once when more than tailMaxOpenBlocks
// are listed. The settle window runs on the clock of the server holding the cursor: a decoded
// cursor starts it again, so clocks of other servers never shorten it.
//
// Start moves up to tailLateness before each poll that read everything, so a poll reads the rows
// stamped from then on. A row stamped more than tailLateness before it becomes visible is not sent
// to a tail that has read past its timestamp.
type TailCursor struct {
	Start      time.Time
	table      TailTable
	partitions map[string]*tailPartition
}

// TailTable is the table a TailCursor names rows of.
type TailTable string

const (
	TailLogs   TailTable = "otel_logs"
	TailTraces TailTable = "otel_traces"
)

// ErrInvalidTailCursor rejects a cursor Encode did not write for the table being tailed.
var ErrInvalidTailCursor = errors.New("invalid tail cursor")

// TailPage is the position of each row one page of a tail read, for Advance.
type TailPage struct {
	More      bool
	positions []partPosition
}

func NewTailCursor(table TailTable, start time.Time) *TailCursor {
	return &TailCursor{Start: start, table: table, partitions: map[string]*tailPartition{}}
}

// Advance records a page's rows as delivered.
func (c *TailCursor) Advance(page TailPage) {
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
// finished, all on this server's clock. A block delivered by finished was visible then, so every
// lower block of its partition is visible tailSettleWindow later, and a poll starting after that
// has delivered them.
func (c *TailCursor) Settle(started, finished time.Time) {
	for _, partition := range c.partitions {
		if !partition.pendingAt.IsZero() && started.Sub(partition.pendingAt) >= tailSettleWindow {
			partition.closeBelow(partition.pending + 1)
			partition.pendingAt = time.Time{}
		}
		if partition.pendingAt.IsZero() && len(partition.blocks) > 0 {
			partition.pending, partition.pendingAt = partition.highest(), finished
		}
	}
	if lateStart := started.Add(-tailLateness); lateStart.After(c.Start) {
		c.Start = lateStart
	}
	// toDate may use a timezone a day off UTC; a day earlier still holds no row stamped after Start.
	oldest := c.Start.UTC().AddDate(0, 0, -1).Format(tailPartitionLayout)
	maps.DeleteFunc(c.partitions, func(id string, _ *tailPartition) bool { return id < oldest })
}

// Encode is the cursor as an opaque, URL-safe string.
func (c *TailCursor) Encode() string {
	wire := tailCursorWire{Table: c.table, Start: c.Start.UnixNano(), Partitions: map[string]tailPartitionWire{}}
	for id, partition := range c.partitions {
		blocks := make([][2]uint64, 0, len(partition.blocks))
		for _, block := range slices.Sorted(maps.Keys(partition.blocks)) {
			blocks = append(blocks, [2]uint64{block, partition.blocks[block]})
		}
		wire.Partitions[id] = tailPartitionWire{Below: partition.below, Blocks: blocks}
	}
	data, err := json.Marshal(wire)
	if err != nil {
		panic(fmt.Sprintf("encode tail cursor: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

// DecodeTailCursor reads a cursor Encode wrote, or returns ErrInvalidTailCursor. Each listed
// block's settle window starts again at now.
func DecodeTailCursor(value string, table TailTable, now time.Time) (*TailCursor, error) {
	if len(value) > tailMaxCursorBytes {
		return nil, ErrInvalidTailCursor
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrInvalidTailCursor
	}
	var wire tailCursorWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return nil, ErrInvalidTailCursor
	}
	if wire.Table != table || len(wire.Partitions) > tailMaxPartitions {
		return nil, ErrInvalidTailCursor
	}
	cursor := NewTailCursor(table, time.Unix(0, wire.Start))
	for id, partitionWire := range wire.Partitions {
		partition, ok := partitionWire.decode(id)
		if !ok {
			return nil, ErrInvalidTailCursor
		}
		if len(partition.blocks) > 0 {
			partition.pending, partition.pendingAt = partition.highest(), now
		}
		cursor.partitions[id] = partition
	}
	if cursor.openBlocks() > tailMaxOpenBlocks {
		return nil, ErrInvalidTailCursor
	}
	return cursor, nil
}

type tailCursorWire struct {
	Table      TailTable                    `json:"t"`
	Start      int64                        `json:"s"`
	Partitions map[string]tailPartitionWire `json:"p,omitempty"`
}

type tailPartitionWire struct {
	Below uint64 `json:"b,omitempty"`
	// Blocks lists [block, last delivered offset] pairs in ascending block order.
	Blocks [][2]uint64 `json:"o,omitempty"`
}

func (w tailPartitionWire) decode(id string) (*tailPartition, bool) {
	if id == "" || len(id) > tailMaxPartitionID {
		return nil, false
	}
	partition := &tailPartition{below: w.Below, blocks: make(map[uint64]uint64, len(w.Blocks))}
	for i, block := range w.Blocks {
		if block[0] < w.Below {
			return nil, false
		}
		if i > 0 && block[0] <= w.Blocks[i-1][0] {
			return nil, false
		}
		partition.blocks[block[0]] = block[1]
	}
	return partition, true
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

func (c *TailCursor) openBlocks() int {
	var open int
	for _, partition := range c.partitions {
		open += len(partition.blocks)
	}
	return open
}

// binder binds the cursor's positions for tailWith, tailJoin and tailNotDelivered, and the query's
// values after them.
func (c *TailCursor) binder() (namedBinder, error) {
	seen := map[string]uint64{}
	below := map[string]uint64{}
	for id, partition := range c.partitions {
		below[id] = partition.below
		for block, offset := range partition.blocks {
			seen[id+"/"+strconv.FormatUint(block, 10)] = offset
		}
	}
	seenJSON, err := json.Marshal(seen)
	if err != nil {
		return namedBinder{}, fmt.Errorf("encode tail positions: %w", err)
	}
	belowJSON, err := json.Marshal(below)
	if err != nil {
		return namedBinder{}, fmt.Errorf("encode tail watermarks: %w", err)
	}
	parameters := ch.Parameters{tailSeenParam: string(seenJSON), tailBelowParam: string(belowJSON)}
	return namedBinder{parameters: parameters}, nil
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
