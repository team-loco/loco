package service

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
)

const sharedMetric = "shared.usage"

const (
	componentAttribute = "loco.platform.component"
	gatewayComponent   = "loco-gateway"
	sharedOtherRegion  = "de-he-1"
	sumAggregation     = "sum"
	teamAttribute      = "team"
	replicaAttribute   = "loco.replica"
	errorLines         = "level:error"
	metricsRPC         = "QueryMetrics"
	requestsRPC        = "QueryRequestMetrics"
	codeAttribute      = "code"
)

// sharedRecord is stored as an error log line, a one-span trace, a gauge point and an access log, all
// from the replica of its name. Its bit is the point's value, so a sum names the points it holds.
type sharedRecord struct {
	name, trace, region, team string
	bit                       int
	resource                  uuid.UUID
	attributes                map[string]string
}

func insertSharedRecords(
	t *testing.T,
	ch *chClient.Client,
	f *observabilityFixture,
	at time.Time,
	rows []sharedRecord,
) {
	t.Helper()
	for _, row := range rows {
		resource := map[string]string{
			workspaceAttribute:           f.workspace.String(),
			resourceAttribute:            row.resource.String(),
			environmentAttribute:         testEnvironmentIDForRequestMetrics,
			retentionAttribute:           "1",
			testTelemetryRegionAttribute: row.region,
			teamAttribute:                row.team,
			replicaAttribute:             row.name,
			componentAttribute:           gatewayComponent,
		}
		access := maps.Clone(row.attributes)
		access["path"], access["duration"], access["response_code"] = "/"+row.name, "5", "200"
		for _, insert := range []struct {
			sql  string
			args []any
		}{
			{
				"INSERT INTO otel_logs (Timestamp, SeverityText, Body, ResourceAttributes, LogAttributes) " +
					"VALUES (?, 'error', ?, ?, ?)",
				[]any{at, row.name, resource, access},
			},
			{
				"INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, ResourceAttributes, SpanAttributes) " +
					"VALUES (?, ?, ?, ?, ?, ?)",
				[]any{at, row.trace, "a1", row.name, resource, row.attributes},
			},
			{
				"INSERT INTO otel_metrics_gauge (MetricName, TimeUnix, Value, ResourceAttributes, Attributes) " +
					"VALUES (?, ?, ?, ?, ?)",
				[]any{sharedMetric, at, float64(row.bit), resource, row.attributes},
			},
		} {
			if err := ch.Conn().Exec(t.Context(), insert.sql, insert.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOneQueryMatchesTheSameRecordsInLogsMetricsAndTraces(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	const webUS, webEU, workerUS = "webus", "webeu", "workerus"
	rows := []sharedRecord{
		{
			webUS,
			strings.Repeat("a", 32),
			testRegion,
			"a",
			1,
			f.resource,
			map[string]string{codeAttribute: "200", "nick": ""},
		},
		{
			webEU,
			strings.Repeat("b", 32),
			sharedOtherRegion,
			"b",
			2,
			f.resource,
			map[string]string{codeAttribute: "503", teamAttribute: "own"},
		},
		{
			workerUS,
			strings.Repeat("c", 32),
			testRegion,
			"a",
			4,
			f.otherResource,
			map[string]string{codeAttribute: "slow"},
		},
	}
	at := time.Now().UTC().Add(-time.Minute)
	insertSharedRecords(t, ch, f, at, rows)
	cfg := observabilityTestConfig
	cfg.Limits.MaxLimit = 100
	client := observabilityTestClient(t, NewObservabilityServer(ch, f.authorizer, f.queries, cfg), f.callers)
	scope := &observabilityv1.Scope{
		WorkspaceId: f.workspace.String(), EnvironmentId: testEnvironmentIDForRequestMetrics,
	}
	start, end := timestamppb.New(at.Add(-time.Second)), timestamppb.New(at.Add(time.Second))

	for query, tc := range map[string]struct {
		want []string
		// notTraces marks a query on a field traces read as a plain span attribute.
		notTraces bool
		// logsOnly marks a query on a field metrics reject; traces read it as a plain span attribute.
		logsOnly bool
	}{
		"":                                    {want: []string{webUS, webEU, workerUS}},
		"resource:WEB":                        {want: []string{webUS, webEU}},
		"resource:web resource:worker":        {},
		"(resource:web OR resource:worker)":   {want: []string{webUS, webEU, workerUS}},
		"-resource:web":                       {want: []string{workerUS}},
		"resource:w*":                         {want: []string{webUS, webEU, workerUS}},
		"resource:missing":                    {},
		"-resource:missing":                   {want: []string{webUS, webEU, workerUS}},
		"team:a":                              {want: []string{webUS, workerUS}},
		"team:b":                              {},
		"team:own":                            {want: []string{webEU}},
		"code:>=500":                          {want: []string{webEU}},
		"-code:>=500":                         {want: []string{webUS, workerUS}},
		"code:200..299":                       {want: []string{webUS}},
		"code:s*":                             {want: []string{workerUS}},
		`nick:""`:                             {want: []string{webUS}},
		`-nick:""`:                            {want: []string{webEU, workerUS}},
		errorLines:                            {want: []string{webUS, webEU, workerUS}, logsOnly: true},
		"-" + errorLines:                      {logsOnly: true},
		"-level:error OR resource:worker":     {want: []string{workerUS}, logsOnly: true},
		"replica:webus":                       {want: []string{webUS}, notTraces: true},
		"-replica:web*":                       {want: []string{workerUS}, notTraces: true},
		"resource:worker OR code:503":         {want: []string{webEU, workerUS}},
		"-(resource:worker OR code:503)":      {want: []string{webUS}},
		"region:US-*":                         {want: []string{webUS, workerUS}, notTraces: true},
		"-region:us-ca-1 OR resource:worker":  {want: []string{webEU, workerUS}, notTraces: true},
		"(resource:web OR team:a) region:us*": {want: []string{webUS, workerUS}, notTraces: true},
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			ctx := callerContext(t, workspaceReader)
			want := slices.Sorted(slices.Values(tc.want))
			check := func(rpc string, got []string) {
				t.Helper()
				if slices.Sort(got); !slices.Equal(got, want) {
					t.Errorf("%s matches %v, want %v", rpc, got, want)
				}
			}
			logs, err := client.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
				Scope:  scope,
				Params: &observabilityv1.QueryLogsParams{StartTime: start, EndTime: end, PageSize: 100, Query: query},
			})
			if err != nil {
				t.Fatal(err)
			}
			check("QueryLogs", logBodies(logs.GetEntries()))

			metrics, err := client.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
				Scope: scope,
				Params: &observabilityv1.QueryMetricsParams{
					StartTime: start, EndTime: end, MetricName: sharedMetric, IntervalSeconds: 3600,
					Aggregation: sumAggregation, CombineResources: true, Query: query,
				},
			})
			requests, requestsErr := client.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
				WorkspaceId: scope.GetWorkspaceId(), EnvironmentId: scope.GetEnvironmentId(),
				ResourceIds: []string{f.resource.String(), f.otherResource.String()},
				StartTime:   start, EndTime: end, IntervalSeconds: 60, Query: query,
			})
			if tc.logsOnly {
				for rpc, rejected := range map[string]error{metricsRPC: err, requestsRPC: requestsErr} {
					if connect.CodeOf(rejected) != connect.CodeInvalidArgument {
						t.Errorf("%s: %v, want invalid argument", rpc, rejected)
					}
				}
				return
			}
			if err != nil || requestsErr != nil {
				t.Fatal(err, requestsErr)
			}
			total := 0
			for _, series := range metrics.GetSeries() {
				for _, point := range series.GetPoints() {
					total += int(point.GetValue())
				}
			}
			var points []string
			for _, row := range rows {
				if total&row.bit != 0 {
					points = append(points, row.name)
				}
			}
			check(metricsRPC, points)

			var paths []string
			for _, bucket := range requests.GetBuckets() {
				paths = append(paths, bucket.GetPath()[1:])
			}
			check(requestsRPC, paths)

			if tc.notTraces {
				return
			}
			traces, err := client.ListTraces(ctx, &observabilityv1.ListTracesRequest{
				Scope:  scope,
				Params: &observabilityv1.ListTracesParams{StartTime: start, EndTime: end, PageSize: 100, Query: query},
			})
			if err != nil {
				t.Fatal(err)
			}
			var spans []string
			for _, summary := range traces.GetSummaries() {
				index := slices.IndexFunc(
					rows,
					func(row sharedRecord) bool { return row.trace == summary.GetTraceId() },
				)
				spans = append(spans, rows[index].name)
			}
			check("ListTraces", spans)
		})
	}
}

// A caller who reads only web sees web's points or none, whatever the query says.
func TestAMetricsQueryNeverWidensTheScope(t *testing.T) {
	t.Parallel()
	ch := newTestClickHouse(t)
	f := newObservabilityFixture(t)
	at := time.Now().UTC().Add(-time.Minute)
	none := map[string]string{}
	insertSharedRecords(t, ch, f, at, []sharedRecord{
		{"readable", strings.Repeat("a", 32), testRegion, "a", 1, f.resource, none},
		{"hidden", strings.Repeat("b", 32), testRegion, "a", 2, f.otherResource, none},
	})
	client := f.client(t, ch)
	ctx := callerContext(t, resourceReader)
	request := func(query string, ids ...string) *observabilityv1.QueryMetricsRequest {
		return &observabilityv1.QueryMetricsRequest{
			Scope: &observabilityv1.Scope{
				WorkspaceId: f.workspace.String(), EnvironmentId: testEnvironmentIDForRequestMetrics, ResourceIds: ids,
			},
			Params: &observabilityv1.QueryMetricsParams{
				StartTime:        timestamppb.New(at.Add(-time.Second)),
				EndTime:          timestamppb.New(at.Add(time.Second)),
				MetricName:       sharedMetric,
				IntervalSeconds:  3600,
				Aggregation:      sumAggregation,
				CombineResources: true,
				Query:            query,
			},
			ReadableResources: true,
		}
	}
	requests := func(query, id string) *observabilityv1.QueryRequestMetricsRequest {
		scope, params := request(query, id).GetScope(), request(query, id).GetParams()
		return &observabilityv1.QueryRequestMetricsRequest{
			WorkspaceId:     scope.GetWorkspaceId(),
			EnvironmentId:   scope.GetEnvironmentId(),
			ResourceIds:     scope.GetResourceIds(),
			StartTime:       params.GetStartTime(),
			EndTime:         params.GetEndTime(),
			IntervalSeconds: 60,
			Query:           query,
		}
	}
	for query, want := range map[string]float64{
		"":                                1,
		"resource:web":                    1,
		"resource:worker":                 0,
		"-resource:web":                   0,
		"resource:unknown":                0,
		"-resource:unknown":               1,
		"resource:web OR resource:worker": 1,
		"team:a OR -resource:web":         1,
		"-(resource:web resource:worker)": 1,
	} {
		for scope, ids := range map[string][]string{"readable": nil, "named": {f.resource.String()}} {
			response, err := client.QueryMetrics(ctx, request(query, ids...))
			if err != nil {
				t.Fatal(err)
			}
			got := 0.0
			for _, series := range response.GetSeries() {
				got += series.GetPoints()[0].GetValue()
			}
			if got != want {
				t.Errorf("%s scope, %q sums to %v, want %v", scope, query, got, want)
			}
		}
		response, err := client.QueryRequestMetrics(ctx, requests(query, f.resource.String()))
		if err != nil {
			t.Fatal(err)
		}
		count := 0.0
		for _, bucket := range response.GetBuckets() {
			if bucket.GetPath() != "/readable" {
				t.Errorf("QueryRequestMetrics with %q returns %s", query, bucket.GetPath())
			}
			count += float64(bucket.GetRequests())
		}
		if count != want {
			t.Errorf("QueryRequestMetrics with %q counts %v requests, want %v", query, count, want)
		}
	}
	_, err := client.QueryMetrics(ctx, request("resource:web", f.otherResource.String()))
	_, requestsErr := client.QueryRequestMetrics(ctx, requests("resource:web", f.otherResource.String()))
	for rpc, err := range map[string]error{metricsRPC: err, requestsRPC: requestsErr} {
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s naming an unreadable resource: %v, want permission denied", rpc, err)
		}
	}
}
