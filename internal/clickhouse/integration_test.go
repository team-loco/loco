package clickhouse

import (
	"cmp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/logquery"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testMaxConns           = 2
	testQueryTimeout       = 10 * time.Second
	testRetentionDays      = 1
	testDataAge            = 10 * time.Minute
	testRowSpacing         = time.Second
	testPageSize           = int32(2)
	testFullPage           = int32(100)
	testIntervalSeconds    = int32(60)
	testMetricName         = "k8s.pod.cpu.usage"
	testOtherWorkspaceID   = "99999999-8888-7777-6666-555555555555"
	testWorkerResourceID   = "ffffffff-eeee-dddd-cccc-bbbbbbbbbbbb"
	testUnknownWorkspaceID = "12121212-3434-5656-7878-909090909090"
	testSharedLabelKey     = "team"
	testSharedLabelValue   = "shared"
	workspaceAttributeKey  = "loco.workspace.id"
	resourceAttributeKey   = "loco.resource.id"
	retentionAttributeKey  = "loco.retention.days"
	environmentAttrKey     = "loco.environment.id"
	testRegion             = "us-ca-1"
	testWorkerRegion       = "de-he-1"
	testUSRegionPattern    = "us-*"
	testEnvironmentID      = "66666666-7777-8888-9999-000000000000"
	testOtherEnvironmentID = "77777777-8888-9999-0000-111111111111"
	avgAggregation         = "avg"
	maxAggregation         = "max"
	rateAggregation        = "rate"
	logsInsertColumns      = "Timestamp, SeverityText, Body, ResourceAttributes, TraceId, SpanId, LogAttributes"
	gaugeInsertColumns     = "ResourceAttributes, MetricName, Attributes, TimeUnix, Value"
	testSeverity           = "INFO"
	testWebValue           = 1.0
	testWebSecondValue     = 3.0
	testWorkerValue        = 5.0
	testOtherWorkspaceVal  = 1000.0
	testOtherEnvironmentV  = 8.0
	testWebAverage         = (testWebValue + testWebSecondValue) / 2
	testWebRowsAllEnvs     = 3
	testWebAllEnvsAverage  = (testWebValue + testWebSecondValue + testOtherEnvironmentV) / testWebRowsAllEnvs
	testSecondGaugeOffset  = 10 * time.Second
	testOtherWorkspaceBody = "other workspace"
)

type logRow struct {
	workspaceID string
	resourceID  string
	body        string
}

var testLogRows = []logRow{
	{workspaceID: testWorkspaceID, resourceID: testResourceID, body: "web 1"},
	{workspaceID: testOtherWorkspaceID, resourceID: testResourceID, body: testOtherWorkspaceBody},
	{workspaceID: testWorkspaceID, resourceID: testWorkerResourceID, body: "worker 1"},
	{workspaceID: testWorkspaceID, resourceID: testResourceID, body: "web 2"},
	{workspaceID: testOtherWorkspaceID, resourceID: testWorkerResourceID, body: testOtherWorkspaceBody},
	{workspaceID: testWorkspaceID, resourceID: testWorkerResourceID, body: "worker 2"},
	{workspaceID: testWorkspaceID, resourceID: testResourceID, body: "web 3"},
}

type gaugeRow struct {
	workspaceID   string
	environmentID string
	resourceID    string
	region        string
	offset        time.Duration
	value         float64
}

var testGaugeRows = []gaugeRow{
	{
		workspaceID:   testWorkspaceID,
		environmentID: testEnvironmentID,
		resourceID:    testResourceID,
		value:         testWebValue,
	},
	{
		workspaceID:   testWorkspaceID,
		environmentID: testEnvironmentID,
		resourceID:    testResourceID,
		offset:        testSecondGaugeOffset,
		value:         testWebSecondValue,
	},
	{
		workspaceID:   testWorkspaceID,
		environmentID: testOtherEnvironmentID,
		resourceID:    testResourceID,
		value:         testOtherEnvironmentV,
	},
	{
		workspaceID:   testWorkspaceID,
		environmentID: testEnvironmentID,
		resourceID:    testWorkerResourceID,
		region:        testWorkerRegion,
		value:         testWorkerValue,
	},
	{
		workspaceID:   testOtherWorkspaceID,
		environmentID: testEnvironmentID,
		resourceID:    testResourceID,
		value:         testOtherWorkspaceVal,
	},
	{
		workspaceID:   testOtherWorkspaceID,
		environmentID: testEnvironmentID,
		resourceID:    testWorkerResourceID,
		value:         testOtherWorkspaceVal,
	},
}

type queryFixture struct {
	client *Client
	conn   driver.Conn
	start  time.Time
	end    time.Time
}

func newQueryFixture(t *testing.T) *queryFixture {
	t.Helper()
	db := clickhousetest.New(t, "loco_obs_query_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	client, err := NewClient(db.DSN, db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatalf("open client: %v", err)
	}
	t.Cleanup(client.Close)
	start := time.Now().UTC().Truncate(time.Minute).Add(-testDataAge)
	fixture := &queryFixture{client: client, conn: client.Conn(), start: start, end: start.Add(testDataAge)}
	fixture.insertLogs(t)
	fixture.insertGauges(t)
	return fixture
}

func tenantAttributes(workspaceID, environmentID, resourceID string) map[string]string {
	return map[string]string{
		"service.name":        "web",
		testSharedLabelKey:    testSharedLabelValue,
		workspaceAttributeKey: workspaceID,
		environmentAttrKey:    environmentID,
		resourceAttributeKey:  resourceID,
		retentionAttributeKey: strconv.Itoa(testRetentionDays),
	}
}

func (f *queryFixture) logTime(index int) time.Time {
	offset := time.Duration(index) * testRowSpacing
	return f.start.Add(offset)
}

func (f *queryFixture) insertLogs(t *testing.T) {
	t.Helper()
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_logs ("+logsInsertColumns+")")
	if err != nil {
		t.Fatalf("prepare logs insert: %v", err)
	}
	for index, row := range testLogRows {
		attrs := tenantAttributes(row.workspaceID, testEnvironmentID, row.resourceID)
		attrs[regionAttribute] = testRegion
		if row.resourceID == testWorkerResourceID {
			attrs[regionAttribute] = testWorkerRegion
		}
		ts := f.logTime(index)
		if err := batch.Append(ts, testSeverity, row.body, attrs, "", "", map[string]string{}); err != nil {
			t.Fatalf("append log row: %v", err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatalf("send log rows: %v", err)
	}
}

func (f *queryFixture) insertGauges(t *testing.T) {
	t.Helper()
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_metrics_gauge ("+gaugeInsertColumns+")")
	if err != nil {
		t.Fatalf("prepare gauge insert: %v", err)
	}
	for _, row := range testGaugeRows {
		attrs := tenantAttributes(row.workspaceID, row.environmentID, row.resourceID)
		attrs[regionAttribute] = cmp.Or(row.region, testRegion)
		ts := f.start.Add(row.offset)
		if err := batch.Append(attrs, testMetricName, map[string]string{}, ts, row.value); err != nil {
			t.Fatalf("append gauge row: %v", err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatalf("send gauge rows: %v", err)
	}
}

func (f *queryFixture) page(t *testing.T, q LogQuery, cursor string) ([]*observabilityv1.LogEntry, string) {
	t.Helper()
	q.Start, q.End, q.Cursor = f.start, f.end, cursor
	response, err := f.client.QueryLogs(t.Context(), q)
	if err != nil {
		t.Fatalf("QueryLogs: %v", err)
	}
	return response.GetEntries(), response.GetNextPageToken()
}

func (f *queryFixture) allPages(t *testing.T, q LogQuery) []string {
	t.Helper()
	var bodies []string
	cursor := ""
	for range testLogRows {
		entries, next := f.page(t, q, cursor)
		for _, entry := range entries {
			if entry.GetResourceId() == "" {
				t.Errorf("entry %q has no resource id", entry.GetBody())
			}
			bodies = append(bodies, entry.GetBody())
		}
		if next == "" {
			return bodies
		}
		cursor = next
	}
	t.Fatalf("pagination did not end after %d pages", len(testLogRows))
	return nil
}

func wantBodies(workspaceID string, resourceIDs []string, order observabilityv1.LogOrder) []string {
	var bodies []string
	for _, row := range testLogRows {
		if row.workspaceID != workspaceID {
			continue
		}
		if len(resourceIDs) > 0 && !slices.Contains(resourceIDs, row.resourceID) {
			continue
		}
		bodies = append(bodies, row.body)
	}
	if order != observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST {
		slices.Reverse(bodies)
	}
	return bodies
}

func TestQueryLogsScopesToWorkspace(t *testing.T) {
	f := newQueryFixture(t)
	newest := observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST
	oldest := observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST
	workerOnly := []string{testWorkerResourceID}
	cases := []struct {
		name  string
		query LogQuery
		want  []string
	}{
		{
			name:  "workspace newest first",
			query: LogQuery{WorkspaceID: testWorkspaceID, Limit: testFullPage, Order: newest},
			want:  wantBodies(testWorkspaceID, nil, newest),
		},
		{
			name:  "workspace oldest first",
			query: LogQuery{WorkspaceID: testWorkspaceID, Limit: testFullPage, Order: oldest},
			want:  wantBodies(testWorkspaceID, nil, oldest),
		},
		{
			name:  "resource filter",
			query: LogQuery{WorkspaceID: testWorkspaceID, ResourceIDs: workerOnly, Limit: testFullPage, Order: newest},
			want:  wantBodies(testWorkspaceID, workerOnly, newest),
		},
		{
			name:  "paged newest first",
			query: LogQuery{WorkspaceID: testWorkspaceID, Limit: testPageSize, Order: newest},
			want:  wantBodies(testWorkspaceID, nil, newest),
		},
		{
			name:  "paged oldest first",
			query: LogQuery{WorkspaceID: testWorkspaceID, Limit: testPageSize, Order: oldest},
			want:  wantBodies(testWorkspaceID, nil, oldest),
		},
		{
			name: "paged resource filter",
			query: LogQuery{
				WorkspaceID: testWorkspaceID,
				ResourceIDs: workerOnly,
				Limit:       testPageSize - 1,
				Order:       oldest,
			},
			want: wantBodies(testWorkspaceID, workerOnly, oldest),
		},
		{
			name:  "other workspace",
			query: LogQuery{WorkspaceID: testOtherWorkspaceID, Limit: testFullPage, Order: oldest},
			want:  wantBodies(testOtherWorkspaceID, nil, oldest),
		},
		{
			name: "label shared across workspaces",
			query: LogQuery{
				WorkspaceID: testWorkspaceID,
				Filter:      logquery.Field{Key: testSharedLabelKey, Value: testSharedLabelValue},
				Limit:       testFullPage,
				Order:       newest,
			},
			want: wantBodies(testWorkspaceID, nil, newest),
		},
		{
			name: "label naming another workspace",
			query: LogQuery{
				WorkspaceID: testWorkspaceID,
				Filter:      logquery.Field{Key: workspaceAttributeKey, Value: testOtherWorkspaceID},
				Limit:       testFullPage,
				Order:       newest,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := f.allPages(t, tc.query)
			if !slices.Equal(got, tc.want) {
				t.Errorf("bodies = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQueryLogsReturnsTenantResourceID(t *testing.T) {
	f := newQueryFixture(t)
	q := LogQuery{
		WorkspaceID: testWorkspaceID,
		Limit:       testFullPage,
		Order:       observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
	}
	entries, _ := f.page(t, q, "")
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.GetResourceId())
	}
	var want []string
	for _, row := range testLogRows {
		if row.workspaceID == testWorkspaceID {
			want = append(want, row.resourceID)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("resource ids = %v, want %v", got, want)
	}
}

func TestLogQueriesPreserveInstrumentationScope(t *testing.T) {
	f := newQueryFixture(t)
	batch, err := f.conn.PrepareBatch(t.Context(),
		"INSERT INTO otel_logs (Timestamp, Body, ResourceAttributes, ScopeName, ScopeVersion)")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stdout-collector@1.0", "application-sdk@2.0", "@"}
	attrs := tenantAttributes(testUnknownWorkspaceID, testEnvironmentID, testResourceID)
	for _, scope := range [][2]string{{"stdout-collector", "1.0"}, {"application-sdk", "2.0"}, {"", ""}} {
		if err = batch.Append(f.end, "request completed", attrs, scope[0], scope[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	q := LogQuery{WorkspaceID: testUnknownWorkspaceID, Start: f.start, End: f.end.Add(time.Minute), Limit: testFullPage}
	page, err := f.client.QueryLogs(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := f.client.QueryTailLogPage(t.Context(), q, TailLogCursor{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	for _, entries := range [][]*observabilityv1.LogEntry{page.GetEntries(), tail.Entries} {
		var got []string
		for _, entry := range entries {
			got = append(got, entry.GetScopeName()+"@"+entry.GetScopeVersion())
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("instrumentation scopes = %q, want %q", got, want)
		}
	}
}

func metricsRequest(start, end time.Time) *MetricsQuery {
	return &MetricsQuery{
		QueryMetricsParams: &observabilityv1.QueryMetricsParams{
			Region:          testRegion,
			StartTime:       timestamppb.New(start),
			EndTime:         timestamppb.New(end),
			MetricName:      testMetricName,
			IntervalSeconds: testIntervalSeconds,
			Aggregation:     avgAggregation,
		},
		WorkspaceID:   testWorkspaceID,
		EnvironmentID: testEnvironmentID,
		ResourceIDs:   []string{testResourceID},
	}
}

func (f *queryFixture) metrics(
	t *testing.T,
	workspaceID string,
	environmentID string,
	region string,
	resourceIDs []string,
) map[string][]float64 {
	t.Helper()
	request := metricsRequest(f.start, f.end)
	request.WorkspaceID, request.EnvironmentID, request.Region = workspaceID, environmentID, region
	request.ResourceIDs = resourceIDs
	series, err := f.client.QueryMetrics(t.Context(), request)
	if err != nil {
		t.Fatalf("QueryMetrics: %v", err)
	}
	values := map[string][]float64{}
	for _, s := range series {
		for _, point := range s.GetPoints() {
			if !point.GetTimestamp().AsTime().Equal(f.start) {
				t.Errorf("%s point at %s, want bucket %s", s.GetResourceId(), point.GetTimestamp().AsTime(), f.start)
			}
			values[s.GetResourceId()] = append(values[s.GetResourceId()], point.GetValue())
		}
	}
	return values
}

func TestQueryMetricsScopesToWorkspaceEnvironmentAndRegion(t *testing.T) {
	f := newQueryFixture(t)
	both := []string{testResourceID, testWorkerResourceID}
	cases := []struct {
		name          string
		workspaceID   string
		environmentID string
		region        string
		resourceIDs   []string
		want          map[string][]float64
	}{
		{
			name:          "both resources",
			workspaceID:   testWorkspaceID,
			environmentID: testEnvironmentID,
			resourceIDs:   both,
			want: map[string][]float64{
				testResourceID:       {testWebAverage},
				testWorkerResourceID: {testWorkerValue},
			},
		},
		{
			name:        "all workspace history without current resource IDs",
			workspaceID: testWorkspaceID, environmentID: testEnvironmentID,
			want: map[string][]float64{testResourceID: {testWebAverage}, testWorkerResourceID: {testWorkerValue}},
		},
		{
			name:          "other workspace history without resource IDs",
			workspaceID:   testOtherWorkspaceID,
			environmentID: testEnvironmentID,
			want: map[string][]float64{
				testResourceID:       {testOtherWorkspaceVal},
				testWorkerResourceID: {testOtherWorkspaceVal},
			},
		},
		{
			name:          "resource filter",
			workspaceID:   testWorkspaceID,
			environmentID: testEnvironmentID,
			resourceIDs:   []string{testWorkerResourceID},
			want:          map[string][]float64{testWorkerResourceID: {testWorkerValue}},
		},
		{
			name:          "region filter",
			workspaceID:   testWorkspaceID,
			environmentID: testEnvironmentID,
			region:        testRegion,
			resourceIDs:   both,
			want:          map[string][]float64{testResourceID: {testWebAverage}},
		},
		{
			name:          "other region",
			workspaceID:   testWorkspaceID,
			environmentID: testEnvironmentID,
			region:        testWorkerRegion,
			resourceIDs:   both,
			want:          map[string][]float64{testWorkerResourceID: {testWorkerValue}},
		},
		{
			name:          "other environment",
			workspaceID:   testWorkspaceID,
			environmentID: testOtherEnvironmentID,
			resourceIDs:   both,
			want:          map[string][]float64{testResourceID: {testOtherEnvironmentV}},
		},
		{
			name:        "every environment",
			workspaceID: testWorkspaceID,
			resourceIDs: both,
			want: map[string][]float64{
				testResourceID:       {testWebAllEnvsAverage},
				testWorkerResourceID: {testWorkerValue},
			},
		},
		{
			name:          "other workspace",
			workspaceID:   testOtherWorkspaceID,
			environmentID: testEnvironmentID,
			resourceIDs:   both,
			want: map[string][]float64{
				testResourceID:       {testOtherWorkspaceVal},
				testWorkerResourceID: {testOtherWorkspaceVal},
			},
		},
		{
			name:          "unknown workspace",
			workspaceID:   testUnknownWorkspaceID,
			environmentID: testEnvironmentID,
			resourceIDs:   both,
			want:          map[string][]float64{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := f.metrics(t, tc.workspaceID, tc.environmentID, tc.region, tc.resourceIDs)
			if len(got) != len(tc.want) {
				t.Errorf("series = %v, want %v", got, tc.want)
			}
			for resourceID, want := range tc.want {
				if !slices.Equal(got[resourceID], want) {
					t.Errorf("%s = %v, want %v", resourceID, got[resourceID], want)
				}
			}
		})
	}
}

func TestLogPagesKeepEqualTimestampsAcrossMerges(t *testing.T) {
	f := newQueryFixture(t)
	timestamp := f.start.Add(time.Minute + time.Nanosecond)
	const copies = 5
	for range copies {
		batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_logs ("+logsInsertColumns+")")
		if err != nil {
			t.Fatal(err)
		}
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		for range copies {
			if err := batch.Append(
				timestamp,
				testSeverity,
				"same log",
				attrs,
				"",
				"",
				map[string]string{},
			); err != nil {
				t.Fatal(err)
			}
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	orders := []observabilityv1.LogOrder{
		observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
		observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	}
	for _, order := range orders {
		cursor := ""
		var count int
		for page := range copies * copies {
			response, err := f.client.QueryLogs(t.Context(), LogQuery{
				WorkspaceID: testWorkspaceID,
				Start:       timestamp,
				End:         timestamp,
				Limit:       testPageSize,
				Cursor:      cursor,
				Order:       order,
			})
			if err != nil {
				t.Fatal(err)
			}
			entries, next := response.GetEntries(), response.GetNextPageToken()
			count += len(entries)
			if page == 0 {
				if err := f.conn.Exec(t.Context(), "OPTIMIZE TABLE otel_logs FINAL"); err != nil {
					t.Fatal(err)
				}
			}
			if next == "" {
				break
			}
			if next == cursor {
				t.Fatal("cursor did not advance")
			}
			cursor = next
		}
		if count != copies*copies {
			t.Fatalf("order %v returned %d logs, want %d", order, count, copies*copies)
		}
	}
}

func TestQueryLogsFiltersRecordedRegionsBeforePagination(t *testing.T) {
	f := newQueryFixture(t)
	for _, order := range []observabilityv1.LogOrder{
		observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST, observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
	} {
		cases := []struct {
			name, filter string
			resources    []string
		}{
			{"case insensitive prefix", "@region:US-*", []string{testResourceID}},
			{"exclude region", "-@region:" + testWorkerRegion, []string{testResourceID}},
			{
				"include OR then exclude",
				"(@region:" + testUSRegionPattern + " OR @region:de-*) -@region:" + testUSRegionPattern,
				[]string{testWorkerResourceID},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := LogQuery{
					WorkspaceID: testWorkspaceID,
					Filter:      mustParse(t, tc.filter),
					Limit:       testPageSize,
					Order:       order,
				}
				got := f.allPages(t, query)
				want := wantBodies(testWorkspaceID, tc.resources, order)
				if !slices.Equal(got, want) {
					t.Fatalf("bodies = %v, want %v", got, want)
				}
			})
		}
	}
}

func TestQueryLogsEnvironmentScopeAcrossPages(t *testing.T) {
	f := newQueryFixture(t)
	for _, environmentID := range []string{testOtherEnvironmentID, ""} {
		attrs := tenantAttributes(testWorkspaceID, environmentID, testResourceID)
		if err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_logs (Timestamp, Body, ResourceAttributes) VALUES (?, ?, ?)",
			f.start.Add(testRowSpacing),
			"outside environment",
			attrs,
		); err != nil {
			t.Fatal(err)
		}
	}
	orders := []observabilityv1.LogOrder{
		observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
		observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST,
	}
	for _, order := range orders {
		q := LogQuery{
			WorkspaceID:   testWorkspaceID,
			Limit:         testPageSize,
			Order:         order,
			EnvironmentID: testEnvironmentID,
		}
		got := f.allPages(t, q)
		want := wantBodies(testWorkspaceID, nil, order)
		if !slices.Equal(got, want) {
			t.Fatalf("environment page bodies = %q, want %q", got, want)
		}
	}
}

func TestQueryLogsCountsMatchesAcrossPages(t *testing.T) {
	f := newQueryFixture(t)
	for _, tc := range []struct {
		name  string
		query LogQuery
		want  int64
	}{
		{name: "workspace", query: LogQuery{WorkspaceID: testWorkspaceID}, want: 5},
		{name: "by resource", query: LogQuery{WorkspaceID: testWorkspaceID, ResourceIDs: []string{testResourceID}}, want: 3},
		{name: "environment", query: LogQuery{WorkspaceID: testWorkspaceID, EnvironmentID: testEnvironmentID}, want: 5},
		{name: "unmatched environment", query: LogQuery{WorkspaceID: testWorkspaceID, EnvironmentID: testOtherEnvironmentID}},
		{name: "filter", query: LogQuery{WorkspaceID: testWorkspaceID, Filter: logquery.Text{Value: "web "}}, want: 3},
		{name: "time range", query: LogQuery{WorkspaceID: testWorkspaceID, End: f.logTime(2)}, want: 2},
		{name: "empty", query: LogQuery{WorkspaceID: testUnknownWorkspaceID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range []observabilityv1.LogOrder{
				observabilityv1.LogOrder_LOG_ORDER_NEWEST_FIRST, observabilityv1.LogOrder_LOG_ORDER_OLDEST_FIRST,
			} {
				q := tc.query
				q.Start, q.Limit, q.Order, q.CountMatches = f.start, testPageSize, order, true
				if q.End.IsZero() {
					q.End = f.end
				}
				var entries int64
				for {
					response, err := f.client.QueryLogs(t.Context(), q)
					if err != nil {
						t.Fatal(err)
					}
					if got := response.GetTotalCount(); got != tc.want {
						t.Fatalf("total_count = %d, want %d", got, tc.want)
					}
					entries += int64(len(response.GetEntries()))
					q.Cursor = response.GetNextPageToken()
					if q.Cursor == "" {
						break
					}
				}
				if entries != tc.want {
					t.Errorf("entries = %d, want %d", entries, tc.want)
				}
			}
		})
	}
}
