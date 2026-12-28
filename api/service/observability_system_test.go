package service

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	"github.com/team-loco/loco/gen/go/loco/admin/v1/adminv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/systemtenant"
)

const (
	systemServiceAttribute = "service.name"
	systemTraceAPI         = "0123456789abcdef0123456789abcdef"
	systemTraceController  = "fedcba9876543210fedcba9876543210"
	systemMetric           = "process.runtime.go.goroutines"
	systemWorkerCluster    = "worker-1"
	workspaceTrace         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	workspaceMetricValue   = 999
	spanError              = "Error"
	apiComponent           = "loco-api"
	maxAggregation         = "max"
	componentKey           = "component"
	clusterKey             = "cluster"
	logInfo                = "INFO"
	apiStarted             = "api started"
	apiLostDatabase        = "api lost its database"
	controllerReconciled   = "controller reconciled"
)

func systemResource(component, cluster string) map[string]string {
	return map[string]string{
		workspaceAttribute:     systemtenant.WorkspaceID,
		retentionAttribute:     "1",
		systemServiceAttribute: component,
		"loco.cluster.id":      cluster,
	}
}

// seedSystemTelemetry stores, under the system tenant, a log, a trace and a metric from the API on
// the control plane and from a controller on a worker cluster, and a workspace's log, trace, span
// in a system trace and metric with the same names and attributes, which every system read must skip.
func seedSystemTelemetry(
	t *testing.T,
) (client adminv1connect.ObservabilityAdminServiceClient, start, end *timestamppb.Timestamp) {
	t.Helper()
	f := newObservabilityFixture(t)
	at := time.Now().UTC().Add(-time.Minute)
	ch := newTestClickHouse(t)
	logs, err := ch.Conn().PrepareBatch(t.Context(), "INSERT INTO otel_logs "+
		"(Timestamp, Body, SeverityText, ResourceAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		body, severity string
		resource       map[string]string
	}{
		{apiStarted, logInfo, systemResource(apiComponent, systemtenant.ControlPlaneClusterID)},
		{apiLostDatabase, "ERROR", systemResource(apiComponent, systemtenant.ControlPlaneClusterID)},
		{controllerReconciled, logInfo, systemResource("loco-controller", systemWorkerCluster)},
		{"workspace log", logInfo, map[string]string{
			workspaceAttribute: f.workspace.String(), retentionAttribute: "1", "service.name": apiComponent,
		}},
	} {
		if err = logs.Append(at, row.body, row.severity, row.resource); err != nil {
			t.Fatal(err)
		}
	}
	if err = logs.Send(); err != nil {
		t.Fatal(err)
	}

	traces, err := ch.Conn().PrepareBatch(t.Context(), "INSERT INTO otel_traces "+
		"(Timestamp, TraceId, SpanId, SpanName, Duration, StatusCode, ResourceAttributes, "+
		"Links.TraceId, Links.SpanId, Links.TraceState, Links.Attributes)")
	if err != nil {
		t.Fatal(err)
	}
	workspaceResource := func() map[string]string {
		resource := systemResource(apiComponent, systemtenant.ControlPlaneClusterID)
		resource[workspaceAttribute] = f.workspace.String()
		return resource
	}
	// The API span links to the controller span and to the workspace trace's span.
	links := []string{systemTraceController, workspaceTrace}
	for i, span := range []struct {
		trace, name, status string
		resource            map[string]string
		links               []string
	}{
		{workspaceTrace, "workspace trace", spanError, workspaceResource(), nil},
		{systemTraceAPI, "workspace span", "", workspaceResource(), nil},
		{systemTraceAPI, "GET /v1/clusters", "", systemResource(apiComponent, systemtenant.ControlPlaneClusterID), links},
		{systemTraceController, "reconcile", spanError, systemResource("loco-controller", systemWorkerCluster), nil},
	} {
		linkSpans := []string{fmt.Sprintf("%016x", 4), fmt.Sprintf("%016x", 1)}[:len(span.links)]
		if err = traces.Append(
			at, span.trace, fmt.Sprintf("%016x", i+1), span.name, uint64(time.Millisecond), span.status, span.resource,
			span.links, linkSpans, make([]string, len(span.links)), make([]map[string]string, len(span.links)),
		); err != nil {
			t.Fatal(err)
		}
	}
	if err = traces.Send(); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		value    float64
		resource map[string]string
	}{
		{10, systemResource(apiComponent, systemtenant.ControlPlaneClusterID)},
		{20, systemResource("loco-controller", systemWorkerCluster)},
		{workspaceMetricValue, workspaceResource()},
	} {
		if err = ch.Conn().Exec(
			t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, ServiceName, MetricName, TimeUnix, Value, Flags) "+
				"VALUES (?, ?, ?, ?, ?, 0)",
			row.resource, row.resource["service.name"], systemMetric, at, row.value,
		); err != nil {
			t.Fatal(err)
		}
	}
	cfg := observabilityTestConfig
	cfg.Limits.MaxLimit = 100
	client = observabilityAdminTestClient(t, NewObservabilityServer(ch, f.authorizer, f.queries, cfg), f.callers)
	return client, timestamppb.New(at.Add(-time.Second)), timestamppb.New(at.Add(time.Second))
}

func TestSystemReadersQueryLogs(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	logBodies := func(t *testing.T, query string) []string {
		t.Helper()
		response, err := client.QueryLogs(callerContext(t, systemReader), &adminv1.QueryLogsRequest{
			Params: &observabilityv1.QueryLogsParams{
				StartTime:         start,
				EndTime:           end,
				Query:             query,
				PageSize:          100,
				IncludeTotalCount: true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if response.GetTotalCount() != int64(len(response.GetEntries())) {
			t.Errorf("total count = %d for %d entries", response.GetTotalCount(), len(response.GetEntries()))
		}
		bodies := make([]string, 0, len(response.GetEntries()))
		for _, entry := range response.GetEntries() {
			bodies = append(bodies, entry.GetBody())
		}
		slices.Sort(bodies)
		return bodies
	}
	for query, want := range map[string][]string{
		"":                                {apiLostDatabase, apiStarted, controllerReconciled},
		"component:loco-api":              {apiLostDatabase, apiStarted},
		"cluster:" + systemWorkerCluster:  {controllerReconciled},
		errorLines:                        {apiLostDatabase},
		"component:loco-api -level:error": {apiStarted},
		"reconciled OR lost":              {apiLostDatabase, controllerReconciled},
		"component:loco-api AND started":  {apiStarted},
	} {
		if got := logBodies(t, query); !slices.Equal(got, want) {
			t.Errorf("query %q = %v, want %v", query, got, want)
		}
	}
}

func TestSystemReadersQueryLogBuckets(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	response, err := client.QueryLogBuckets(callerContext(t, systemAdmin), &adminv1.QueryLogBucketsRequest{
		Params: &observabilityv1.QueryLogBucketsParams{
			StartTime:       start,
			EndTime:         end,
			IntervalSeconds: 60,
			GroupBy:         observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_LEVEL,
			Query:           "component:loco-api",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, bucket := range response.GetBuckets() {
		total += bucket.GetCount()
	}
	if total != 2 {
		t.Errorf("buckets count %d logs, want the API's 2: %v", total, response.GetBuckets())
	}
}

func TestSystemReadersTailLogs(t *testing.T) {
	t.Parallel()
	client, start, _ := seedSystemTelemetry(t)
	stream, err := client.TailLogs(callerContext(t, systemReader), &adminv1.TailLogsRequest{
		Params: &observabilityv1.TailLogsParams{
			StartTime: start,
			Query:     "cluster:" + systemWorkerCluster,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for {
		message, err := stream.Receive()
		if err != nil {
			t.Fatalf("tail ended without an entry: %v", err)
		}
		for _, entry := range message.GetEntries() {
			if entry.GetBody() != controllerReconciled {
				t.Fatalf("tail entry = %q, want the controller's", entry.GetBody())
			}
			return
		}
	}
}

func TestSystemReadersQueryMetrics(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	for _, tc := range []struct {
		attributes map[string]string
		want       float64
	}{
		{map[string]string{componentKey: apiComponent}, 10},
		{map[string]string{componentKey: "loco-controller"}, 20},
		{map[string]string{clusterKey: systemtenant.ControlPlaneClusterID}, 10},
		{map[string]string{clusterKey: systemWorkerCluster}, 20},
		{map[string]string{componentKey: apiComponent, clusterKey: systemWorkerCluster}, 0},
	} {
		response, err := client.QueryMetrics(callerContext(t, systemReader), &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				StartTime:       start,
				EndTime:         end,
				MetricName:      systemMetric,
				IntervalSeconds: 60,
				Aggregation:     maxAggregation,
				Attributes:      tc.attributes,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == 0 {
			if len(response.GetSeries()) != 0 {
				t.Errorf("attributes %v: series %v, want none", tc.attributes, response.GetSeries())
			}
		} else if len(response.GetSeries()) != 1 || response.GetSeries()[0].GetPoints()[0].GetValue() != tc.want {
			t.Errorf("attributes %v: series %v, want one at %v", tc.attributes, response.GetSeries(), tc.want)
		}
	}
}

func TestSystemReadersFilterMetricsByQuery(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	for query, want := range map[string]float64{
		"component:loco-ap*":                            10,
		"-component:loco-api":                           20,
		"component:loco-*":                              30,
		"cluster:worker-1":                              20,
		"cluster:worker-1 component:loco-api":           0,
		"(cluster:worker-1 OR cluster:control-plane)":   30,
		"component:nothing OR -component:nothing":       30,
		"-cluster:worker-1 (component:loco-api OR a:b)": 10,
	} {
		response, err := client.QueryMetrics(callerContext(t, systemReader), &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				StartTime: start, EndTime: end, MetricName: systemMetric, IntervalSeconds: 3600,
				Aggregation: sumAggregation, Query: query,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := 0.0
		for _, series := range response.GetSeries() {
			for _, point := range series.GetPoints() {
				got += point.GetValue()
			}
		}
		if got != want {
			t.Errorf("%s sums to %v, want %v", query, got, want)
		}
	}
}

func TestSystemReadersQueryMetricsByNode(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	ch := newTestClickHouse(t)
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	const (
		nodeMetric = "k8s.node.cpu.usage"
		nodeA      = "node-a"
		nodeB      = "node-b"
		nodeKey    = "node"
	)
	for _, row := range []struct {
		node, cluster, workspace, pointNode string
		value                               float64
	}{
		{nodeA, systemWorkerCluster, systemtenant.WorkspaceID, "", 0.2},
		{nodeA, systemWorkerCluster, systemtenant.WorkspaceID, "", 0.6},
		{nodeB, systemWorkerCluster, systemtenant.WorkspaceID, "", 0.9},
		{nodeA, "other-cluster", systemtenant.WorkspaceID, "", 70},
		{nodeA, systemWorkerCluster, f.workspace.String(), "", 99},
		{"node-c", systemWorkerCluster, systemtenant.WorkspaceID, nodeA, 7},
	} {
		resource := systemResource("loco-otel", row.cluster)
		resource[workspaceAttribute] = row.workspace
		resource[nodeAttribute] = row.node
		attributes := map[string]string{}
		if row.pointNode != "" {
			attributes[nodeKey] = row.pointNode
		}
		if err := ch.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, Attributes, MetricName, TimeUnix, Value) "+
				"VALUES (?, ?, ?, ?, ?)",
			resource, attributes, nodeMetric, at, row.value,
		); err != nil {
			t.Fatal(err)
		}
	}
	client := observabilityAdminTestClient(
		t, NewObservabilityServer(ch, f.authorizer, f.queries, observabilityTestConfig), f.callers,
	)
	for node, want := range map[string]float64{nodeA: 0.4, nodeB: 0.9, "unreported-node": 0} {
		t.Run(node, func(t *testing.T) {
			response, err := client.QueryMetrics(callerContext(t, systemReader), &adminv1.QueryMetricsRequest{
				Params: &observabilityv1.QueryMetricsParams{
					StartTime:       timestamppb.New(at.Add(-time.Second)),
					EndTime:         timestamppb.New(at.Add(time.Second)),
					MetricName:      nodeMetric,
					IntervalSeconds: 60,
					Aggregation:     "avg",
					Attributes:      map[string]string{"cluster": systemWorkerCluster, nodeKey: node},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if want == 0 {
				if len(response.GetSeries()) != 0 {
					t.Fatalf("node %s = %v, want no data", node, response.GetSeries())
				}
				return
			}
			if len(response.GetSeries()) != 1 || len(response.GetSeries()[0].GetPoints()) != 1 {
				t.Fatalf("node %s = %v, want one point", node, response.GetSeries())
			}
			if got := response.GetSeries()[0].GetPoints()[0].GetValue(); math.Abs(got-want) > 1e-9 {
				t.Fatalf("node %s = %v, want %v", node, got, want)
			}
		})
	}
}

func TestSystemReadersGroupMetricsUpToTheDefaultTopGroups(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	ch := newTestClickHouse(t)
	at := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	const clusters = defaultTopGroups + 1
	for i := range clusters {
		resource := systemResource("loco-otel", fmt.Sprintf("cluster-%02d", i))
		if err := ch.Conn().Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, MetricName, TimeUnix, Value) VALUES (?, ?, ?, ?)",
			resource, systemMetric, at, float64(i),
		); err != nil {
			t.Fatal(err)
		}
	}
	client := observabilityAdminTestClient(
		t, NewObservabilityServer(ch, f.authorizer, f.queries, observabilityTestConfig), f.callers,
	)
	response, err := client.QueryMetrics(callerContext(t, systemReader), &adminv1.QueryMetricsRequest{
		Params: &observabilityv1.QueryMetricsParams{
			StartTime:       timestamppb.New(at.Add(-time.Second)),
			EndTime:         timestamppb.New(at.Add(time.Second)),
			MetricName:      systemMetric,
			IntervalSeconds: 60,
			Aggregation:     maxAggregation,
		},
		GroupBy: observabilityv1.MetricGroup_METRIC_GROUP_CLUSTER,
	})
	if err != nil {
		t.Fatal(err)
	}
	var rest []*observabilityv1.MetricSeries
	for _, series := range response.GetSeries() {
		if series.GetRest() {
			rest = append(rest, series)
		}
	}
	if len(response.GetSeries()) != defaultTopGroups+1 || len(rest) != 1 ||
		rest[0].GetPoints()[0].GetValue() != 0 {
		t.Fatalf("series = %v, want %d clusters and a rest of cluster-00", response.GetSeries(), defaultTopGroups)
	}
}

func TestSystemReadersQueryTraces(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	ctx := callerContext(t, systemReader)
	for query, want := range map[string][]string{
		"":                          {systemTraceAPI, systemTraceController},
		"component:loco-controller": {systemTraceController},
		"cluster:" + systemtenant.ControlPlaneClusterID: {systemTraceAPI},
		"status:error": {systemTraceController},
	} {
		list, err := client.ListTraces(ctx, &adminv1.ListTracesRequest{
			Params: &observabilityv1.ListTracesParams{
				StartTime: start,
				EndTime:   end,
				Query:     query,
				PageSize:  100,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(list.GetSummaries()))
		for _, summary := range list.GetSummaries() {
			got = append(got, summary.GetTraceId())
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("ListTraces %q = %v, want %v", query, got, want)
		}
		buckets, err := client.QueryTraceBuckets(ctx, &adminv1.QueryTraceBucketsRequest{
			Params: &observabilityv1.QueryTraceBucketsParams{
				StartTime:       start,
				EndTime:         end,
				Query:           query,
				IntervalSeconds: 60,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if count := buckets.GetTotal().GetTraceCount(); count != uint64(len(want)) {
			t.Errorf("QueryTraceBuckets %q counts %d traces, want %d", query, count, len(want))
		}
	}
	columns, err := client.ListTraces(ctx, &adminv1.ListTracesRequest{
		Params: &observabilityv1.ListTracesParams{
			StartTime:            start,
			EndTime:              end,
			TraceIds:             []string{systemTraceAPI},
			AttributeKeys:        []string{systemServiceAttribute},
			IncludeAttributeKeys: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns.GetSummaries()) != 1 {
		t.Fatalf("ListTraces attribute columns = %v", columns)
	}
	if root := columns.GetSummaries()[0]; root.GetAttributes()[systemServiceAttribute] != apiComponent ||
		!slices.Contains(root.GetAvailableAttributeKeys(), systemServiceAttribute) {
		t.Errorf("ListTraces attribute columns = %v", root)
	}
	trace, err := client.GetTrace(ctx, &adminv1.GetTraceRequest{
		Params: &observabilityv1.GetTraceParams{
			TraceId: systemTraceAPI,
		},
	})
	if err != nil || len(trace.GetSpans()) != 1 || trace.GetSpans()[0].GetName() != "GET /v1/clusters" {
		t.Fatalf("GetTrace = %v, %v", trace, err)
	}
	if linkedTo := trace.GetLinkedTo(); len(linkedTo) != 1 || linkedTo[0].GetName() != "reconcile" {
		t.Errorf("GetTrace linked to = %v, want only the controller span", linkedTo)
	}
}

func TestSystemScopeRejectsWorkspaceFiltersAndNumbersOnIdentities(t *testing.T) {
	t.Parallel()
	client, start, end := seedSystemTelemetry(t)
	ctx := callerContext(t, systemReader)
	const workspaceOnly = " applies to workspaces, not to the installation scope"
	for query, want := range map[string]string{
		"resource:web":  "resource" + workspaceOnly,
		"build:web":     "build",
		"component:>5":  "component does not compare numbers",
		"-cluster:1..2": "cluster does not compare numbers",
		"node:<=3":      "node does not compare numbers",
	} {
		_, logsErr := client.QueryLogs(ctx, &adminv1.QueryLogsRequest{
			Params: &observabilityv1.QueryLogsParams{
				StartTime: start,
				EndTime:   end,
				Query:     query,
			},
		})
		_, tracesErr := client.ListTraces(ctx, &adminv1.ListTracesRequest{
			Params: &observabilityv1.ListTracesParams{
				StartTime: start,
				EndTime:   end,
				Query:     query,
			},
		})
		_, metricsErr := client.QueryMetrics(ctx, &adminv1.QueryMetricsRequest{
			Params: &observabilityv1.QueryMetricsParams{
				StartTime: start, EndTime: end, MetricName: systemMetric, IntervalSeconds: 60,
				Aggregation: maxAggregation, Query: query,
			},
		})
		for call, err := range map[string]error{"logs": logsErr, "traces": tracesErr, "metrics": metricsErr} {
			if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) {
				t.Errorf("%s with %s: %v, want invalid argument saying %q", call, query, err, want)
			}
		}
	}
}
