package clickhouse

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/logquery"
)

func TestTailPageFiltersDuplicatesAndLargeCursorAcrossMerges(t *testing.T) {
	f := newQueryFixture(t)
	const search = "tail ' ? {tail_seen:String} %_"
	timestamp := f.end.Add(time.Nanosecond)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[testSharedLabelKey] = search
	attrs[regionAttribute] = testRegion
	batch, err := f.conn.PrepareBatch(
		t.Context(),
		"INSERT INTO otel_logs (Timestamp, SeverityText, Body, ResourceAttributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		key, value, severity, body string
		at                         time.Time
	}{
		{at: timestamp}, {at: timestamp}, {at: timestamp},
		{at: timestamp.Add(time.Hour)},
		{key: workspaceAttributeKey, value: testOtherWorkspaceID, at: timestamp},
		{key: environmentAttrKey, value: testOtherEnvironmentID, at: timestamp},
		{key: environmentAttrKey, value: "", at: timestamp},
		{body: strings.Replace(search, "%_", "expanded", 1), at: timestamp},
		{key: resourceAttributeKey, value: testWorkerResourceID, at: timestamp},
		{key: regionAttribute, value: testWorkerRegion, at: timestamp},
		{key: regionAttribute, value: "us-west-test", at: timestamp},
		{key: testSharedLabelKey, value: "other", at: timestamp},
		{severity: "ERROR", at: timestamp},
		{at: timestamp.Add(-time.Nanosecond)},
	}
	for _, row := range rows {
		copyAttrs := maps.Clone(attrs)
		if row.key != "" {
			copyAttrs[row.key] = row.value
		}
		severity := row.severity
		if severity == "" {
			severity = testSeverity
		}
		body := row.body
		if body == "" {
			body = search
		}
		if appendErr := batch.Append(row.at, severity, body, copyAttrs); appendErr != nil {
			t.Fatal(appendErr)
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	query := LogQuery{
		WorkspaceID:   testWorkspaceID,
		EnvironmentID: testEnvironmentID,
		ResourceIDs:   []string{testResourceID},
		Start:         timestamp,
		Filter: logquery.And{Terms: []logquery.Expr{
			logquery.Text{Value: search},
			logquery.Field{Key: LevelField, Value: testSeverity},
			logquery.Field{Key: testSharedLabelKey, Value: search},
			logquery.Field{Key: RegionField, Match: logquery.Prefix, Value: testUSPrefix},
			logquery.Not{Term: logquery.Field{Key: RegionField, Match: logquery.Prefix, Value: "us-west-"}},
		}},
		Limit: testFullPage,
	}
	large := NewTailCursor(TailLogs, timestamp)
	for i := range tailMaxOpenBlocks {
		large.Advance(TailPage{positions: []partPosition{{partitionID: "20000101", blockNumber: uint64(i)}}})
	}
	page, err := f.client.QueryTailLogPage(t.Context(), query, large)
	if err != nil {
		t.Fatal(err)
	}
	const expected = 4
	if len(page.Entries) != expected || page.More {
		t.Fatalf("large cursor page=%d entries, more=%v", len(page.Entries), page.More)
	}
	cursor := NewTailCursor(TailLogs, timestamp)
	query.Limit = 1
	var count int
	for i := range expected {
		page, err = f.client.QueryTailLogPage(t.Context(), query, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) != 1 {
			t.Fatalf("page %d entries=%d", i, len(page.Entries))
		}
		entry := page.Entries[0]
		if entry.GetBody() != search || entry.GetResourceId() != testResourceID ||
			entry.GetResourceAttributes()[workspaceAttributeKey] != testWorkspaceID {
			t.Fatalf("unexpected record: %v", entry)
		}
		count += len(page.Entries)
		cursor.Advance(page.TailPage)
		if page.More != (i < expected-1) {
			t.Fatalf("page %d more=%v", i, page.More)
		}
		if i == 0 {
			if mergeErr := f.conn.Exec(t.Context(), "OPTIMIZE TABLE otel_logs FINAL"); mergeErr != nil {
				t.Fatal(mergeErr)
			}
		}
	}
	page, err = f.client.QueryTailLogPage(t.Context(), query, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 0 || count != expected {
		t.Fatalf("delivered=%d, repeated=%d", count, len(page.Entries))
	}
}

const (
	tailTestWorkspaceID = "abababab-cdcd-efef-0101-232323232323"
	tailTestOtherBody   = "another workspace"
)

// A replicated table can make a block visible after a higher-numbered one. Attaching a merged
// part from another table reproduces that on plain MergeTree: its rows keep the block numbers
// they were merged with.
func TestTailResumesFromCursorAcrossOutOfOrderBlocks(t *testing.T) {
	f := newQueryFixture(t)
	timestamp := f.end.Add(time.Second)
	insert := func(table, workspace, body string) {
		t.Helper()
		batch, err := f.conn.PrepareBatch(
			t.Context(),
			"INSERT INTO "+table+" (Timestamp, SeverityText, Body, ResourceAttributes)",
		)
		if err != nil {
			t.Fatal(err)
		}
		attrs := tenantAttributes(workspace, testEnvironmentID, testResourceID)
		if err := batch.Append(timestamp, testSeverity, body, attrs); err != nil {
			t.Fatal(err)
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert("otel_logs", tailTestWorkspaceID, "first")
	var first uint64
	if err := f.conn.QueryRow(t.Context(), "SELECT max(_block_number) FROM otel_logs").Scan(&first); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		insert("otel_logs", testOtherWorkspaceID, tailTestOtherBody)
	}
	insert("otel_logs", tailTestWorkspaceID, "second")

	if err := f.conn.Exec(t.Context(), "CREATE TABLE late_logs AS otel_logs"); err != nil {
		t.Fatal(err)
	}
	for range first {
		insert("late_logs", testOtherWorkspaceID, tailTestOtherBody)
	}
	insert("late_logs", tailTestWorkspaceID, "late")
	if err := f.conn.Exec(t.Context(), "OPTIMIZE TABLE late_logs FINAL"); err != nil {
		t.Fatal(err)
	}

	query := LogQuery{WorkspaceID: tailTestWorkspaceID, Start: timestamp, Limit: 1}
	tail := func(cursor *TailCursor) []string {
		t.Helper()
		var bodies []string
		for {
			page, err := f.client.QueryTailLogPage(t.Context(), query, cursor)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range page.Entries {
				bodies = append(bodies, entry.GetBody())
			}
			cursor.Advance(page.TailPage)
			if !page.More {
				cursor.Settle(time.Now(), time.Now())
				return bodies
			}
		}
	}
	cursor := NewTailCursor(TailLogs, timestamp)
	if got := tail(cursor); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("first tail = %v", got)
	}
	encoded := cursor.Encode()

	partition := timestamp.UTC().Format("20060102")
	if err := f.conn.Exec(
		t.Context(),
		"ALTER TABLE otel_logs ATTACH PARTITION ID '"+partition+"' FROM late_logs",
	); err != nil {
		t.Fatal(err)
	}
	var lateBlock uint64
	if err := f.conn.QueryRow(
		t.Context(),
		"SELECT _block_number FROM otel_logs WHERE Body = 'late'",
	).Scan(&lateBlock); err != nil {
		t.Fatal(err)
	}
	if lateBlock != first+1 {
		t.Fatalf("late row is in block %d, want %d between the delivered blocks", lateBlock, first+1)
	}

	resumed, err := DecodeTailCursor(encoded, TailLogs, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := tail(resumed); !slices.Equal(got, []string{"late"}) {
		t.Fatalf("resumed tail = %v, want only the late line", got)
	}
	if got := tail(resumed); len(got) != 0 {
		t.Fatalf("second resumed poll repeated %v", got)
	}
}
