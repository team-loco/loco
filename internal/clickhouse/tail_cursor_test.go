package clickhouse

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

const tailTestMaxEncodedCursor = 65536

func tailPage(partition string, blocks ...uint64) TailLogPage {
	page := TailLogPage{}
	for _, block := range blocks {
		page.positions = append(
			page.positions,
			partPosition{partitionID: partition, blockNumber: block, blockOffset: block * 2},
		)
	}
	return page
}

func TestTailCursorRoundTrips(t *testing.T) {
	t.Parallel()
	cursor := NewTailLogCursor(time.Unix(0, 1_765_000_000_123_456_789))
	cursor.Advance(tailPage("20261214", 3, 9))
	cursor.Settle(time.UnixMilli(1000), time.UnixMilli(2000))
	cursor.Advance(tailPage("20261215", 1, 2, 40))
	decoded, err := DecodeTailLogCursor(cursor.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, cursor) || !decoded.Start.Equal(cursor.Start) {
		t.Fatalf("decoded %+v, want %+v", decoded, cursor)
	}
}

func TestTailCursorSettlesBlocksOnceTheWindowPasses(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_765_000_000, 0)
	cursor := NewTailLogCursor(at)
	cursor.Advance(tailPage("p", 5, 7))
	cursor.Settle(at, at)
	cursor.Advance(tailPage("p", 9))
	cursor.Settle(at.Add(tailSettleWindow-time.Millisecond), at.Add(tailSettleWindow))
	partition := cursor.partitions["p"]
	if partition.below != 0 || len(partition.blocks) != 3 {
		t.Fatalf("settled before the window passed: %+v", partition)
	}
	cursor.Settle(at.Add(tailSettleWindow), at.Add(tailSettleWindow+time.Second))
	if partition.below != 8 || !reflect.DeepEqual(partition.blocks, map[uint64]uint64{9: 18}) {
		t.Fatalf("after the window: %+v, want below 8 and block 9 open", partition)
	}
	if partition.pending != 9 || !partition.pendingAt.Equal(at.Add(tailSettleWindow+time.Second)) {
		t.Fatalf("next pending block = %d at %v", partition.pending, partition.pendingAt)
	}
}

func TestTailCursorStaysBoundedAtMaximumInsertRates(t *testing.T) {
	t.Parallel()
	cursor := NewTailLogCursor(time.Unix(math.MaxInt32, 0))
	page := TailLogPage{}
	for i := range uint64(tailMaxOpenBlocks) {
		page.positions = append(page.positions, partPosition{
			partitionID: "20261215",
			blockNumber: math.MaxUint64 / 2 / tailMaxOpenBlocks * (i + 1),
			blockOffset: math.MaxUint64,
		})
	}
	cursor.Advance(page)
	cursor.partitions["20261215"].pendingAt = time.UnixMilli(math.MaxInt64)
	if size := len(cursor.Encode()); size > tailTestMaxEncodedCursor {
		t.Fatalf("largest cursor encodes to %d bytes, want at most %d", size, tailTestMaxEncodedCursor)
	}
	if _, err := DecodeTailLogCursor(cursor.Encode()); err != nil {
		t.Fatalf("largest cursor does not decode: %v", err)
	}
	cursor.Advance(tailPage("20261216", 1))
	if open := cursor.openBlocks(); open != 2 {
		t.Fatalf("over the cap the cursor keeps %d blocks, want each partition's highest", open)
	}
	if partition := cursor.partitions["20261215"]; len(partition.blocks) != 1 ||
		partition.below != page.positions[tailMaxOpenBlocks-1].blockNumber {
		t.Fatalf("compacted partition = %+v", partition)
	}
}

func TestTailCursorRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	valid := NewTailLogCursor(time.Unix(1, 0))
	valid.Advance(tailPage("p", 1, 2))
	raw, err := base64.RawURLEncoding.DecodeString(valid.Encode())
	if err != nil {
		t.Fatal(err)
	}
	encode := func(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }
	header := binary.AppendVarint(nil, 1)
	partition := func(id string, blocks ...uint64) []byte {
		data := binary.AppendUvarint(nil, uint64(len(id)))
		data = append(data, id...)
		data = append(data, 0, 0, 0)
		data = binary.AppendUvarint(data, uint64(len(blocks)))
		for _, delta := range blocks {
			data = append(data, byte(delta), 0)
		}
		return data
	}
	twice := append(binary.AppendUvarint(header, 2), append(partition("p", 1), partition("p", 2)...)...)
	for name, value := range map[string]string{
		"not base64":         "%%%",
		"truncated":          encode(raw[:len(raw)-1]),
		"trailing bytes":     encode(append(raw, 0)),
		"empty":              "",
		"repeated block":     encode(append(binary.AppendUvarint(header, 1), partition("p", 1, 0)...)),
		"repeated partition": encode(twice),
		"empty partition":    encode(append(binary.AppendUvarint(header, 1), partition("")...)),
		"huge count":         encode(binary.AppendUvarint(header, math.MaxUint64)),
	} {
		if _, err := DecodeTailLogCursor(value); !errors.Is(err, ErrInvalidLogCursor) {
			t.Errorf("%s: error = %v, want ErrInvalidLogCursor", name, err)
		}
	}
}
