package clickhouse

import (
	"maps"
	"slices"
	"testing"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/systemtenant"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testBucketID    = "01a11886-e710-7fc9-a6e9-5e0c367f2cb1"
	testBucketHost  = "media-0a1b2c3d.s3.us-ca-1.apps.test"
	testBucketName  = "media-0a1b2c3d"
	testBucketOther = "other-0a1b2c3d"

	testOtherBucketID   = "01a11886-e710-7fc9-a6e9-5e0c367f2cb2"
	testOtherBucketHost = testBucketOther + ".s3.us-ca-1.apps.test"
)

// gatewayComponent and gatewayPathAttribute are the component and path field of a gateway access log record.
const (
	gatewayComponent       = "loco-gateway"
	gatewayPathAttribute   = "path"
	gatewayStatusAttribute = "response_code"
)

var testRequestLimits = RequestMetricsLimits{MaxGroups: 100, MaxMemoryBytes: 256 * 1024 * 1024, MaxRowsRead: 10000000}

func TestRequestMetricsCombinePathsAndReportTraffic(t *testing.T) {
	f := newQueryFixture(t)
	for _, record := range []struct{ path, status, in, out, firstByte string }{
		{"/media/a.png", "200", "0", "500", "4"},
		{"/media/b/c.txt", "404", "100", "20", "8"},
		{"/media?list-type=2", "503", "0", "30", "-"},
	} {
		f.insertGatewayLog(t, tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID), map[string]string{
			gatewayPathAttribute: record.path, gatewayStatusAttribute: record.status, "bytes_received": record.in,
			"bytes_sent": record.out, "response_duration": record.firstByte,
		})
	}
	got, err := f.client.QueryRequestMetrics(
		t.Context(),
		f.requestMetrics(true, testResourceID),
		nil,
		testRequestLimits,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 1 {
		t.Fatalf("buckets = %v, want one for every path", got.GetBuckets())
	}
	bucket := got.GetBuckets()[0]
	counts := []uint64{
		bucket.GetRequests(),
		bucket.GetClientErrors(),
		bucket.GetServerErrors(),
		bucket.GetBytesIn(),
		bucket.GetBytesOut(),
	}
	if bucket.GetPath() != "" || bucket.GetResourceId() != testResourceID ||
		!slices.Equal(counts, []uint64{3, 1, 1, 100, 550}) {
		t.Fatalf("bucket = %v, want 3 requests, 1 client and 1 server error, 100 bytes in and 550 out", bucket)
	}
	if bucket.GetTtfbP50Millis() < 4 || bucket.GetTtfbP95Millis() > 8 {
		t.Fatalf("time to first byte p50 %v p95 %v, want within the 4 and 8 recorded",
			bucket.GetTtfbP50Millis(), bucket.GetTtfbP95Millis())
	}
}

func TestRequestMetricsReadABucketByItsHostAndKeepResourcesApart(t *testing.T) {
	f := newQueryFixture(t)
	shared := map[string]string{componentAttribute: gatewayComponent, retentionAttributeKey: "7"}
	for _, record := range []struct {
		attrs     map[string]string
		authority string
	}{
		{shared, testBucketHost},
		{shared, testBucketHost + ":443"},
		{shared, testOtherBucketHost},
		{shared, "third-0a1b2c3d.s3.us-ca-1.apps.test"},
		// A workspace's own records never count toward a bucket, whatever host they name.
		{tenantAttributes(testOtherWorkspaceID, testEnvironmentID, testWorkerResourceID), testBucketHost},
		{tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID), "web.apps.test"},
	} {
		f.insertGatewayLog(t, maps.Clone(record.attrs), map[string]string{
			gatewayPathAttribute: "/a.png", gatewayStatusAttribute: "200", "authority": record.authority,
		})
	}
	req := f.requestMetrics(true, testResourceID, testBucketID, testOtherBucketID)
	hosts := map[string]string{testBucketID: testBucketHost, testOtherBucketID: testOtherBucketHost}
	got, err := f.client.QueryRequestMetrics(t.Context(), req, hosts, testRequestLimits)
	if err != nil {
		t.Fatal(err)
	}
	requests := map[string]uint64{}
	for _, bucket := range got.GetBuckets() {
		requests[bucket.GetResourceId()] += bucket.GetRequests()
	}
	if !maps.Equal(requests, map[string]uint64{testResourceID: 1, testBucketID: 2, testOtherBucketID: 1}) {
		t.Fatalf("requests by resource = %v, want the service's 1 and each bucket host's own", requests)
	}
}

func TestQueryMetricsReadsBucketGaugesByName(t *testing.T) {
	f := newQueryFixture(t)
	const metric = "rustfs_bucket_usage_objects_total"
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_metrics_gauge ("+gaugeInsertColumns+")")
	if err != nil {
		t.Fatal(err)
	}
	system := map[string]string{
		workspaceAttributeKey: systemtenant.WorkspaceID,
		retentionAttributeKey: "7",
		regionAttribute:       testRegion,
	}
	for _, sample := range []struct {
		attrs  map[string]string
		bucket string
		value  float64
	}{
		{system, testBucketName, 7},
		{system, testBucketOther, 100},
		// A workspace's own gauge with the same label never counts toward the bucket.
		{tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID), testBucketName, 1000},
	} {
		if err = batch.Append(
			sample.attrs,
			metric,
			map[string]string{BucketAttribute: sample.bucket},
			f.start,
			sample.value,
		); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
	req := metricsRequest(f.start, f.end)
	req.MetricName, req.Aggregation, req.IntervalSeconds = metric, "max", 3600
	req.EnvironmentID, req.ResourceIDs, req.BucketNames = testEnvironmentID, []string{
		testBucketID,
	}, []string{
		testBucketName,
	}
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || series[0].GetResourceId() != testBucketName || len(series[0].GetPoints()) != 1 ||
		series[0].GetPoints()[0].GetValue() != 7 {
		t.Fatalf("series = %v, want the bucket's own gauge, 7, under its name", series)
	}
}

func (f *queryFixture) requestMetrics(combine bool, resources ...string) *observabilityv1.QueryRequestMetricsRequest {
	return &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID, ResourceIds: resources,
		StartTime: timestamppb.New(f.start), EndTime: timestamppb.New(f.end), IntervalSeconds: 3600,
		CombinePaths: combine,
	}
}

// insertGatewayLog records one gateway access log line, taking 10 ms, with attrs and fields.
func (f *queryFixture) insertGatewayLog(t *testing.T, attrs, fields map[string]string) {
	t.Helper()
	attrs[regionAttribute] = testRegion
	attrs[platformComponentAttribute] = gatewayComponent
	fields[DurationField] = "10"
	if err := f.conn.Exec(t.Context(),
		"INSERT INTO otel_logs (Timestamp,ResourceAttributes,LogAttributes) VALUES (?,?,?)",
		f.start, attrs, fields,
	); err != nil {
		t.Fatal(err)
	}
}
