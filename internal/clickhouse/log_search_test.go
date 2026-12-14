package clickhouse

import (
	"slices"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

func TestQueryLogsSearchMatchesWholeWords(t *testing.T) {
	f := newQueryFixture(t)
	bodies := []string{
		`Payment 100% complete; status_ok; C:\temp\record`,
		`Payment 1000 complete; statusXok; C:temprecord`,
		`trailing\`,
		"café_東京 50%",
		"caféX東京 500",
		"Connection reset by peer",
		"connection was reset",
		"TIMEOUT waiting for upstream",
		"timeouts exceeded",
		"“timeout” upstream",
		"timeout… retrying",
	}
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_logs ("+logsInsertColumns+")")
	if err != nil {
		t.Fatal(err)
	}
	for index, body := range bodies {
		for _, tenant := range []struct{ workspaceID, resourceID string }{
			{testWorkspaceID, testResourceID},
			{testOtherWorkspaceID, testResourceID},
			{testWorkspaceID, testWorkerResourceID},
		} {
			attributes := tenantAttributes(tenant.workspaceID, testEnvironmentID, tenant.resourceID)
			timestamp := f.end.Add(time.Duration(index) * time.Nanosecond)
			if appendErr := batch.Append(
				timestamp, testSeverity, body, attributes, "", "", map[string]string{},
			); appendErr != nil {
				t.Fatal(appendErr)
			}
		}
	}
	if sendErr := batch.Send(); sendErr != nil {
		t.Fatal(sendErr)
	}
	f.start = f.end
	f.end = f.start.Add(time.Duration(len(bodies)) * time.Nanosecond)
	for _, order := range []observabilityv1.LogOrder{
		observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
		observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	} {
		t.Run(order.String(), func(t *testing.T) {
			for _, tc := range []struct {
				name, query string
				want        []int
			}{
				{"whole word ignoring case and non-ASCII neighbors", "timeout", []int{7}},
				{"fragment", "time", nil},
				{"upper case query", "PAYMENT", []int{0, 1}},
				{"phrase", `"connection reset"`, []int{5}},
				{"words of a phrase apart", "connection reset", []int{5, 6}},
				{"word then punctuation", "100%", []int{0}},
				{"underscore splits words", "status_ok", []int{0}},
				{"word after a backslash", "record", []int{0}},
				{"punctuation only", `\`, []int{0, 2}},
				{"percent", "%", []int{0, 3}},
				{"unicode word", "café", []int{3}},
				{"unicode words", "café_東京", []int{3}},
				{"case outside A to Z", "CAFÉ", nil},
				{"missing", "not-present", nil},
				{"negated word", "-reset -payment -timeout", []int{2, 3, 4, 8, 9, 10}},
				{"non-ASCII punctuation is part of the word", "“timeout”", []int{9}},
				{"word with trailing ellipsis", "timeout…", []int{10}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var want []string
					for _, index := range tc.want {
						want = append(want, bodies[index])
					}
					if order == observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST {
						slices.Reverse(want)
					}
					query := LogQuery{
						WorkspaceID: testWorkspaceID, ResourceIDs: []string{testResourceID},
						Limit: testPageSize, Order: order, Filter: mustParse(t, tc.query),
					}
					got := f.allPages(t, query)
					if !slices.Equal(got, want) {
						t.Fatalf("query %s returned %q, want %q", tc.query, got, want)
					}
				})
			}
		})
	}
}
