package clickhouse

import (
	"slices"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestQueryMetricsReturnsTheNewestGaugeSampleOfEachBucket(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "rustfs_bucket_usage_objects_total"
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	for offset, value := range map[time.Duration]float64{0: 9, 20 * time.Second: 3, 10 * time.Second: 7} {
		if err := f.conn.Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes,MetricName,TimeUnix,Value) VALUES (?,?,?,?)",
			attrs, metric, f.start.Add(offset), value,
		); err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(f.start, f.end)
	req.MetricName, req.Aggregation, req.IntervalSeconds = metric, "last", 3600
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != 3 {
		t.Fatalf("series = %v, want one point holding the newest sample, 3", series)
	}
}

func TestQueryMetricsSplitsCounterRatesByAnAttribute(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "rustfs_s3_http_requests_total"
	batch, err := f.conn.PrepareBatch(t.Context(),
		"INSERT INTO otel_metrics_sum (ResourceAttributes, Attributes, MetricName, TimeUnix, Value, "+
			"AggregationTemporality, IsMonotonic)")
	if err != nil {
		t.Fatal(err)
	}
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	for _, sample := range []struct {
		outcome string
		at      time.Duration
		value   float64
	}{
		{"2xx", 0, 10}, {"2xx", time.Minute, 70}, {"4xx", 0, 1}, {"4xx", time.Minute, 7},
	} {
		point := map[string]string{"outcome": sample.outcome}
		if err = batch.Append(
			attrs, point, metric, f.start.Add(sample.at), sample.value, cumulativeTemporality, true,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	req := metricsRequest(f.start, f.end)
	req.MetricName, req.Aggregation, req.IntervalSeconds = metric, "rate", 3600
	req.GroupByAttribute, req.TopGroups = "outcome", 20
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	increase := map[string]float64{}
	for _, s := range series {
		for _, point := range s.GetPoints() {
			increase[s.GetLabels()["outcome"]] += point.GetValue() * 3600
		}
	}
	if len(increase) != 2 || increase["2xx"] <= increase["4xx"] || increase["4xx"] <= 0 {
		t.Fatalf("requests by outcome = %v, want 2xx and 4xx apart with more 2xx", increase)
	}
}

func TestRequestMetricsCombinePathsAndReportBytesAndTimeToFirstByte(t *testing.T) {
	f := newQueryFixture(t)
	for _, record := range []struct{ path, in, out, firstByte string }{
		{"/media/a.png", "0", "500", "4"},
		{"/media/b/c.txt", "100", "20", "8"},
		{"/media?list-type=2", "0", "30", "-"},
	} {
		f.insertGatewayLog(t, testResourceID, record.path, map[string]string{
			"bytes_received": record.in, "bytes_sent": record.out, "response_duration": record.firstByte,
		})
	}
	got, err := f.client.QueryRequestMetrics(t.Context(), &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID, ResourceIds: []string{testResourceID},
		StartTime: timestamppb.New(f.start), EndTime: timestamppb.New(f.end), IntervalSeconds: 3600,
		CombinePaths: true,
	}, RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 1 {
		t.Fatalf("buckets = %v, want one for every path", got.GetBuckets())
	}
	bucket := got.GetBuckets()[0]
	traffic := []uint64{bucket.GetRequests(), bucket.GetBytesIn(), bucket.GetBytesOut()}
	if bucket.GetPath() != "" || !slices.Equal(traffic, []uint64{3, 100, 550}) {
		t.Fatalf("bucket = %v, want 3 requests, 100 bytes in and 550 out on no path", bucket)
	}
	if bucket.GetTtfbP50Millis() < 4 || bucket.GetTtfbP95Millis() > 8 {
		t.Fatalf("time to first byte p50 %v p95 %v, want within the 4 and 8 recorded",
			bucket.GetTtfbP50Millis(), bucket.GetTtfbP95Millis())
	}
}

func TestRequestMetricsKeepEachRequestedResourceApart(t *testing.T) {
	f := newQueryFixture(t)
	for resource, firstByte := range map[string]string{testResourceID: "5", testWorkerResourceID: "50"} {
		f.insertGatewayLog(t, resource, "/media/a.png", map[string]string{"response_duration": firstByte})
	}
	got, err := f.client.QueryRequestMetrics(t.Context(), &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID,
		ResourceIds: []string{testResourceID, testWorkerResourceID},
		StartTime:   timestamppb.New(f.start), EndTime: timestamppb.New(f.end), IntervalSeconds: 3600,
		CombinePaths: true,
	}, RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000})
	if err != nil {
		t.Fatal(err)
	}
	firstByte := map[string]float64{}
	for _, bucket := range got.GetBuckets() {
		firstByte[bucket.GetResourceId()] = bucket.GetTtfbP95Millis()
	}
	if len(got.GetBuckets()) != 2 || firstByte[testResourceID] != 5 || firstByte[testWorkerResourceID] != 50 {
		t.Fatalf("buckets = %v, want one per resource with its own time to first byte", got.GetBuckets())
	}
}

// insertGatewayLog records one gateway access log line of a 200 response to path for resource,
// with fields besides.
func (f *queryFixture) insertGatewayLog(t *testing.T, resource, path string, fields map[string]string) {
	t.Helper()
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, resource)
	attrs[regionAttribute] = testRegion
	attrs[platformComponentAttribute] = "loco-gateway"
	fields["path"], fields[DurationField], fields["response_code"] = path, "10", "200"
	if err := f.conn.Exec(t.Context(),
		"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)",
		f.start, attrs, fields,
	); err != nil {
		t.Fatal(err)
	}
}
