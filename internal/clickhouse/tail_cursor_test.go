package clickhouse

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func tailPage(partition string, blocks ...uint64) TailPage {
	page := TailPage{}
	for _, block := range blocks {
		page.positions = append(
			page.positions,
			partPosition{partitionID: partition, blockNumber: block, blockOffset: block * 2},
		)
	}
	return page
}

func TestTailCursorRoundTripsAndRestartsTheSettleWindow(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_765_000_000, 0)
	cursor := NewTailCursor(TailLogs, time.Unix(0, 1_765_000_000_123_456_789))
	cursor.Advance(tailPage("20261214", 3, 9))
	cursor.Settle(at, at)
	cursor.Advance(tailPage("20261215", 1, 2, 40))
	resumedAt := at.Add(time.Hour)
	decoded, err := DecodeTailCursor(cursor.Encode(), TailLogs, resumedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !decoded.Start.Equal(cursor.Start) {
		t.Fatalf("start = %v, want %v", decoded.Start, cursor.Start)
	}
	for id, partition := range cursor.partitions {
		got := decoded.partitions[id]
		if got.below != partition.below || !reflect.DeepEqual(got.blocks, partition.blocks) {
			t.Fatalf("partition %s = %+v, want %+v", id, got, partition)
		}
		if got.pending != partition.highest() || !got.pendingAt.Equal(resumedAt) {
			t.Fatalf(
				"partition %s settles from %d at %v, want its highest block at the resume",
				id,
				got.pending,
				got.pendingAt,
			)
		}
	}
}

func TestTailCursorSettlesBlocksOnceTheWindowPasses(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_765_000_000, 0)
	cursor := NewTailCursor(TailLogs, at)
	cursor.Advance(tailPage("20251208", 5, 7))
	cursor.Advance(tailPage("20251209", 2))
	cursor.Settle(at, at)
	cursor.Advance(tailPage("20251208", 9))
	cursor.Settle(at.Add(tailSettleWindow-time.Millisecond), at.Add(tailSettleWindow))
	partition := cursor.partitions["20251208"]
	if partition.below != 0 || len(partition.blocks) != 3 {
		t.Fatalf("settled before the window passed: %+v", partition)
	}
	cursor.Settle(at.Add(tailSettleWindow), at.Add(tailSettleWindow+time.Second))
	if partition.below != 8 || !reflect.DeepEqual(partition.blocks, map[uint64]uint64{9: 18}) {
		t.Fatalf("after the window: %+v, want below 8 and block 9 open", partition)
	}
	if other := cursor.partitions["20251209"]; other.below != 3 || len(other.blocks) != 0 {
		t.Fatalf("other partition = %+v, want below 3", other)
	}
	if partition.pending != 9 || !partition.pendingAt.Equal(at.Add(tailSettleWindow+time.Second)) {
		t.Fatalf("next pending block = %d at %v", partition.pending, partition.pendingAt)
	}
}

func TestTailCursorStartTrailsTheLastFullPollAndDropsOlderPartitions(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	cursor := NewTailCursor(TailLogs, start)
	cursor.Advance(tailPage("20261201", 1))
	cursor.Advance(tailPage("20261214", 2))
	cursor.Advance(tailPage("20261215", 3))
	poll := time.Date(2026, 12, 15, 0, 5, 0, 0, time.UTC)
	cursor.Settle(poll, poll)
	if want := poll.Add(-tailLateness); !cursor.Start.Equal(want) {
		t.Fatalf("start = %v, want %v", cursor.Start, want)
	}
	if _, kept := cursor.partitions["20261201"]; kept {
		t.Fatal("kept a partition a day older than the start")
	}
	if len(cursor.partitions) != 2 {
		t.Fatalf("partitions = %v, want the start's day, the one before and later ones", cursor.partitions)
	}
	cursor.Settle(start, start)
	if want := poll.Add(-tailLateness); !cursor.Start.Equal(want) {
		t.Fatalf("an earlier poll moved the start back to %v", cursor.Start)
	}
}

func TestTailCursorStaysBoundedAtMaximumInsertRates(t *testing.T) {
	t.Parallel()
	cursor := NewTailCursor(TailLogs, time.Unix(math.MaxInt32, 0))
	page := TailPage{}
	for i := range uint64(tailMaxOpenBlocks) {
		page.positions = append(page.positions, partPosition{
			partitionID: "20261215",
			blockNumber: math.MaxUint64 - tailMaxOpenBlocks + i,
			blockOffset: math.MaxUint64,
		})
	}
	cursor.Advance(page)
	for day := range tailMaxPartitions - 1 {
		cursor.partitions[fmt.Sprintf("2026%04d", day)] = &tailPartition{
			below:  math.MaxUint64,
			blocks: map[uint64]uint64{},
		}
	}
	encoded := cursor.Encode()
	if len(encoded) > tailMaxCursorBytes {
		t.Fatalf("largest cursor encodes to %d bytes, want at most %d", len(encoded), tailMaxCursorBytes)
	}
	if _, err := DecodeTailCursor(encoded, TailLogs, time.Now()); err != nil {
		t.Fatalf("largest cursor does not decode: %v", err)
	}
	cursor.Advance(tailPage("20261216", 1))
	if open := cursor.openBlocks(); open != 2 {
		t.Fatalf("over the cap the cursor keeps %d blocks, want each partition's highest", open)
	}
	if partition := cursor.partitions["20261215"]; partition.below != page.positions[tailMaxOpenBlocks-1].blockNumber {
		t.Fatalf("compacted partition = %+v", partition)
	}
}

func TestTailCursorRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	encode := func(json string) string { return base64.RawURLEncoding.EncodeToString([]byte(json)) }
	partitions := make([]string, tailMaxPartitions+1)
	for day := range partitions {
		partitions[day] = fmt.Sprintf(`"p%d":{}`, day)
	}
	manyPartitions := `{"t":"otel_logs","s":1,"p":{` + strings.Join(partitions, ",") + "}}"
	blocks := make([]string, tailMaxOpenBlocks+1)
	for block := range blocks {
		blocks[block] = fmt.Sprintf("[%d,0]", block)
	}
	manyBlocks := `{"t":"otel_logs","s":1,"p":{"p":{"o":[` + strings.Join(blocks, ",") + "]}}}"
	for name, value := range map[string]string{
		"not base64":          "%%%",
		"other table":         NewTailCursor(TailTraces, time.Now()).Encode(),
		"not json":            encode("{"),
		"wrong type":          encode(`{"t":"otel_logs","s":"x"}`),
		"block below":         encode(`{"t":"otel_logs","s":1,"p":{"p":{"b":5,"o":[[4,0]]}}}`),
		"repeated block":      encode(`{"t":"otel_logs","s":1,"p":{"p":{"o":[[1,0],[1,2]]}}}`),
		"descending blocks":   encode(`{"t":"otel_logs","s":1,"p":{"p":{"o":[[2,0],[1,0]]}}}`),
		"empty partition":     encode(`{"t":"otel_logs","s":1,"p":{"":{}}}`),
		"too many blocks":     encode(manyBlocks),
		"too many partitions": encode(manyPartitions),
		"too long":            encode(`{"t":"otel_logs","s":1,"x":"` + strings.Repeat("a", tailMaxCursorBytes) + `"}`),
	} {
		if _, err := DecodeTailCursor(value, TailLogs, time.Now()); !errors.Is(err, ErrInvalidTailCursor) {
			t.Errorf("%s: error = %v, want ErrInvalidTailCursor", name, err)
		}
	}
}
