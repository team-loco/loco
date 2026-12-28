package clickhouse

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	storedLines = 40
	hugeLine    = 20
	pageBytes   = 3 << 20
)

// insertLargeLines stores storedLines lines a second apart, of 200 kB each except hugeLine, of 4.5 MB, and
// returns the first one's time.
func insertLargeLines(t *testing.T, f *queryFixture) time.Time {
	t.Helper()
	start := f.end.Add(time.Hour)
	if err := f.conn.Exec(t.Context(), `INSERT INTO otel_logs (Timestamp, Body, ResourceAttributes, LogAttributes)
		SELECT ? + toIntervalSecond(number),
			concat('line-', leftPad(toString(number), 2, '0'), ' ',
				if(number = ?, repeat('€€', 750000), repeat('x', 200000))), ?, map('stream', 'app')
		FROM numbers(?)`,
		start, hugeLine, tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID), storedLines,
	); err != nil {
		t.Fatal(err)
	}
	return start
}

// checkLargeLines fails unless the pages hold every stored line once, in order, each page in pageBytes.
func checkLargeLines(t *testing.T, pages [][]*observabilityv1.LogEntry, newestFirst bool) {
	t.Helper()
	var got []string
	for i, page := range pages {
		if size := proto.Size(&observabilityv1.QueryLogsResponse{Entries: page}); size > pageBytes {
			t.Errorf("page %d is %d bytes, over %d", i, size, pageBytes)
		}
		for _, entry := range page {
			name, _, _ := strings.Cut(entry.GetBody(), " ")
			got = append(got, name)
			huge := name == fmt.Sprintf("line-%02d", hugeLine)
			cut := strings.HasSuffix(entry.GetBody(), cutLineNotice) && len(entry.GetLogAttributes()) == 0
			if cut != huge || !utf8.ValidString(entry.GetBody()) {
				t.Errorf("%s: %d bytes, cut %v; want only the 4.5 MB line cut", name, len(entry.GetBody()), cut)
			}
		}
	}
	want := make([]string, storedLines)
	for i := range want {
		want[i] = fmt.Sprintf("line-%02d", i)
	}
	if newestFirst {
		slices.Reverse(want)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%d pages hold %v, want %v", len(pages), got, want)
	}
}

func TestQueryLogsEndsAPageAtItsByteLimit(t *testing.T) {
	f := newQueryFixture(t)
	start := insertLargeLines(t, f)
	for _, order := range []observabilityv1.LogOrder{
		observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
		observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	} {
		t.Run(order.String(), func(t *testing.T) {
			q := LogQuery{
				WorkspaceID: testWorkspaceID, Start: start, End: start.Add(time.Hour), Limit: 1000, Order: order,
			}
			var pages [][]*observabilityv1.LogEntry
			for range storedLines {
				response, err := f.client.QueryLogs(t.Context(), q)
				if err != nil {
					t.Fatal(err)
				}
				pages = append(pages, response.GetEntries())
				if q.Cursor = response.GetNextPageToken(); q.Cursor == "" {
					break
				}
			}
			checkLargeLines(t, pages, order == observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST)
		})
	}
}

func TestTailLogsEndsABatchAtItsByteLimit(t *testing.T) {
	f := newQueryFixture(t)
	start := insertLargeLines(t, f)
	cursor := NewTailCursor(TailLogs, start)
	var pages [][]*observabilityv1.LogEntry
	for range storedLines {
		page, err := f.client.QueryTailLogPage(t.Context(), LogQuery{WorkspaceID: testWorkspaceID, Limit: 1000}, cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page.Entries)
		cursor.Advance(page.TailPage)
		if !page.More {
			break
		}
	}
	checkLargeLines(t, pages, false)
}
