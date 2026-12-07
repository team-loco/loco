package clickhouse

import (
	"slices"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/logquery"
)

func TestQueryLogsMatchesPathsInTheJSONMessage(t *testing.T) {
	f := newQueryFixture(t)
	const (
		ada    = `{"user":{"id":42,"name":"Ada"},"roles":["admin","dev"],"amount":1.50,"ok":true,"note":"a<b"}`
		cafe   = `{"user":{"id":"7"},"msg":"café open","path":"/api/orders"}`
		text   = "plain text user id 42"
		suffix = `{"user":{"id":"42x"}}`
		items  = `{"items":[{"sku":"A-1"},{"sku":"B-2"}],"n":null,"empty":""}`
		spaced = " {\n  \"user\": {\"id\": 42}\n}"
		whole  = `{"user":{"id":42.0}}`
	)
	bodies := []string{ada, cafe, text, suffix, items, spaced, whole}
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_logs ("+logsInsertColumns+")")
	if err != nil {
		t.Fatal(err)
	}
	attributes := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	for index, body := range bodies {
		timestamp := f.end.Add(time.Duration(index) * time.Nanosecond)
		if err := batch.Append(timestamp, testSeverity, body, attributes, "", "", map[string]string{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	f.start = f.end
	f.end = f.start.Add(time.Duration(len(bodies)) * time.Nanosecond)
	for query, want := range map[string][]string{
		"@user.id:42":         {ada, spaced, whole},
		"-@user.id:42":        {cafe, text, suffix, items},
		"@user.id:4*":         {ada, suffix, spaced, whole},
		"@user.id:>10":        {ada, spaced, whole},
		"@user.id:5..10":      {cafe},
		"@user.name:Ada":      {ada},
		"@user.name:ada":      {},
		"@roles[1]:dev":       {ada},
		"@roles[2]:dev":       {},
		"@amount:>=1.5":       {ada},
		"@ok:true":            {ada},
		`@note:"a<b"`:         {ada},
		`@msg:"café open"`:    {cafe},
		"@msg:caf*":           {cafe},
		"@path:/api/*":        {cafe},
		"@items[1].sku:B-2":   {items},
		"@user:x":             {},
		`@empty:""`:           {items},
		`-@empty:""`:          {ada, cafe, text, suffix, spaced, whole},
		`@n:""`:               {},
		"user.id:7":           {},
		"@user.id:42 OR open": {ada, cafe, spaced, whole},
	} {
		t.Run(query, func(t *testing.T) {
			expr, err := logquery.Parse(query)
			if err != nil {
				t.Fatal(err)
			}
			got := f.allPages(t, LogQuery{
				WorkspaceID: testWorkspaceID, ResourceIDs: []string{testResourceID}, Filter: expr,
				Limit: testPageSize, Order: observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
			})
			if !slices.Equal(got, want) {
				t.Fatalf("%s returned %q, want %q", query, got, want)
			}
		})
	}
}
