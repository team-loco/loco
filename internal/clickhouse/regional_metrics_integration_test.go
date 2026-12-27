package clickhouse

import (
	"context"
	"errors"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestRegionalUsageWeightsPodsByReportedShareBeforeCombiningResources(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "regional.cpu.usage"
	f.insertPodSamples(t, metric, false,
		podSample{testWorkspaceID, testResourceID, podA, f.start, 2},
		podSample{testWorkspaceID, testResourceID, podA, f.start.Add(10 * time.Second), 4},
		podSample{testWorkspaceID, testResourceID, podB, f.start, 5},
		podSample{testWorkspaceID, testWorkerResourceID, podA, f.start, 7},
		podSample{testOtherWorkspaceID, testResourceID, podA, f.start, 1000},
	)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute], attrs[replicaAttribute] = testWorkerRegion, podA
	if err := f.conn.Exec(
		t.Context(),
		"INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?)",
		attrs,
		metric,
		f.start,
		11,
	); err != nil {
		t.Fatal(err)
	}
	req := metricsRequest(f.start, f.end)
	req.ResourceIDs = nil
	req.Region = ""
	req.MetricName = metric
	req.ByRegion, req.SumPods = true, true
	check := func(want map[string]float64) {
		t.Helper()
		got, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, s := range got {
			if len(s.GetPoints()) != 1 {
				t.Fatalf("points=%v", s)
			}
			values[s.GetResourceId()+"/"+s.GetLabels()[regionAttribute]] = s.GetPoints()[0].GetValue()
		}
		assertPodValues(t, values, want)
	}
	// podB reports for half the bucket podA covers, as an old and a new pod do during a rollout.
	check(
		map[string]float64{
			testResourceID + "/" + testRegion:       5.5,
			testWorkerResourceID + "/" + testRegion: 7,
			testResourceID + "/" + testWorkerRegion: 11,
		},
	)
	req.CombineResources = true
	check(map[string]float64{"/" + testRegion: 12.5, "/" + testWorkerRegion: 11})
	req.Regions = []string{testWorkerRegion}
	check(map[string]float64{"/" + testWorkerRegion: 11})
	req.SumPods = false
	check(map[string]float64{"/" + testWorkerRegion: 11})
}

func TestRequestMetricsGroupsRouteTemplatesByRegionWithinScope(t *testing.T) {
	const usersTemplate = "/users/:id"
	f := newQueryFixture(t)
	insert := func(workspace, env, resource, region, path, duration, status string, gateway bool) {
		t.Helper()
		attrs := tenantAttributes(workspace, env, resource)
		attrs[regionAttribute] = region
		if gateway {
			attrs[platformComponentAttribute] = "loco-gateway"
		}
		logs := map[string]string{"path": path, "duration": duration, "response_code": status}
		if err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)",
			f.start,
			attrs,
			logs,
		); err != nil {
			t.Fatal(err)
		}
	}
	insert(
		testWorkspaceID,
		testEnvironmentID,
		testResourceID,
		testRegion,
		"/users/123?token=private",
		"10",
		"200",
		true,
	)
	insert(testWorkspaceID, testEnvironmentID, testResourceID, testRegion, "/users/124?token=other", "30", "503", true)
	insert(testWorkspaceID, testEnvironmentID, testResourceID, testWorkerRegion, "/users/456", "90", "200", true)
	insert(testOtherWorkspaceID, testEnvironmentID, testResourceID, testRegion, "/users/123", "1000", "500", true)
	insert(testWorkspaceID, testOtherEnvironmentID, testResourceID, testRegion, "/users/123", "1000", "500", true)
	insert(testWorkspaceID, testEnvironmentID, testWorkerResourceID, testRegion, "/users/123", "1000", "500", true)
	insert(testWorkspaceID, testEnvironmentID, testResourceID, testRegion, "/users/123", "1000", "500", false)
	req := &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId:     testWorkspaceID,
		EnvironmentId:   testEnvironmentID,
		ResourceIds:     []string{testResourceID},
		StartTime:       timestamppb.New(f.start),
		EndTime:         timestamppb.New(f.end),
		IntervalSeconds: 60,
	}
	got, err := f.client.QueryRequestMetrics(
		t.Context(),
		req,
		nil,
		MetricsFilter{},
		RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 2 {
		t.Fatalf("buckets=%v", got)
	}
	for _, b := range got.GetBuckets() {
		if b.GetRegion() == testRegion {
			if b.GetPath() != usersTemplate || b.GetRequests() != 2 || b.GetServerErrors() != 1 {
				t.Fatalf("bucket=%v", b)
			}
			if b.GetP50Millis() < 10 || b.GetP50Millis() > 30 || b.GetP95Millis() != 30 {
				t.Fatalf("bucket=%v", b)
			}
		} else if b.GetRegion() != testWorkerRegion {
			t.Fatalf("unexpected region=%v", b)
		}
	}
	req.Regions = []string{testWorkerRegion}
	req.Path = "456"
	got, err = f.client.QueryRequestMetrics(
		t.Context(),
		req,
		nil,
		MetricsFilter{},
		RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 1 || got.GetBuckets()[0].GetPath() != usersTemplate {
		t.Fatalf("filtered=%v", got)
	}
	req.Path = usersTemplate
	got, err = f.client.QueryRequestMetrics(
		t.Context(),
		req,
		nil,
		MetricsFilter{},
		RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 1 || got.GetBuckets()[0].GetRequests() != 1 {
		t.Fatalf("template filter=%v", got)
	}
	for _, path := range []string{"/files/a1B2c3D4e5F6g7H8i9J0", "/posts/release-2026-notes-edition"} {
		insert(testWorkspaceID, testEnvironmentID, testResourceID, testRegion, path, "10", "200", true)
	}
	for filter, want := range map[string]string{
		"/files/": "/files/:id",
		"/posts/": "/posts/release-2026-notes-edition",
	} {
		req.Regions, req.Path = nil, filter
		got, err = f.client.QueryRequestMetrics(
			t.Context(),
			req,
			nil,
			MetricsFilter{},
			RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.GetBuckets()) != 1 || got.GetBuckets()[0].GetPath() != want {
			t.Fatalf("filter %q=%v, want path %q", filter, got, want)
		}
	}
	req.Regions = nil
	req.Path = ""
	if _, err = f.client.QueryRequestMetrics(
		t.Context(),
		req,
		nil,
		MetricsFilter{},
		RequestMetricsLimits{MaxGroups: 1, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000},
	); !errors.Is(
		err,
		ErrRequestMetricsTooBroad,
	) {
		t.Fatalf("error=%v, expected full path/region/time grouping limit", err)
	}
}

func TestCombinedGatewayMetricsMergeCountsWithinEachRegion(t *testing.T) {
	f := newQueryFixture(t)
	for _, sample := range []struct {
		resource, region string
		counts           []uint64
		requests         float64
	}{
		{testResourceID, testRegion, []uint64{100, 0, 0}, 100},
		{testWorkerResourceID, testRegion, []uint64{0, 1, 0}, 1},
		{testResourceID, testWorkerRegion, []uint64{0, 1, 0}, 1},
	} {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, sample.resource)
		attrs[regionAttribute] = sample.region
		at := f.start.Add(time.Minute)
		if err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_histogram (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,"+
				"BucketCounts,ExplicitBounds,AggregationTemporality) VALUES (?,?,?,?,?,?,1)",
			attrs,
			"cluster.upstream_rq_time",
			f.start,
			at,
			sample.counts,
			[]float64{100, 200},
		); err != nil {
			t.Fatal(err)
		}
		if err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_sum (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,"+
				"Value,AggregationTemporality,IsMonotonic) VALUES (?,?,?,?,?,1,true)",
			attrs,
			counterMetric,
			f.start,
			at,
			sample.requests,
		); err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(f.start, f.start.Add(time.Minute))
	req.ResourceIDs = nil
	req.Region = ""
	req.CombineResources = true
	req.ByRegion = true
	check := func(want map[string]float64) {
		t.Helper()
		got, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, s := range got {
			if s.GetResourceId() != "" || len(s.GetPoints()) != 1 {
				t.Fatalf("series=%v", s)
			}
			values[s.GetLabels()[regionAttribute]] = s.GetPoints()[0].GetValue()
		}
		assertPodValues(t, values, want)
	}
	req.MetricName = counterMetric
	req.Aggregation = rateAggregation
	check(map[string]float64{testRegion: 101.0 / 60, testWorkerRegion: 1.0 / 60})
	req.MetricName = histogramMetric
	req.Aggregation = trafficQuantile
	check(map[string]float64{testRegion: 95.95, testWorkerRegion: 195})
}

func TestRequestMetricsDeadlineKeepsBudgetAndCallerCancellationDistinct(t *testing.T) {
	f := newQueryFixture(t)
	f.client.queryTimeout = time.Nanosecond
	req := &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID, ResourceIds: []string{testResourceID},
		StartTime: timestamppb.New(f.start), EndTime: timestamppb.New(f.end), IntervalSeconds: 60,
	}
	limits := RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000}
	if _, err := f.client.QueryRequestMetrics(
		t.Context(),
		req,
		nil,
		MetricsFilter{},
		limits,
	); !errors.Is(
		err,
		ErrRequestMetricsTooBroad,
	) {
		t.Fatalf("local budget error=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.client.QueryRequestMetrics(
		ctx,
		req,
		nil,
		MetricsFilter{},
		limits,
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("caller cancellation=%v", err)
	}
}
