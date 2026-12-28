package clickhouse

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/systemtenant"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	testBucketID      = "01a11886-e710-7fc9-a6e9-5e0c367f2cb1"
	testBucketName    = "media-0a1b2c3d"
	testOtherBucketID = "01a11886-e710-7fc9-a6e9-5e0c367f2cb2"
	testBucketOther   = "other-0a1b2c3d"
)

// testObjectPath is the path of the object a test request reads.
const testObjectPath = "/a.png"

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
		f.insertGatewayLog(t, bucketRecord(testBucketName), map[string]string{
			gatewayPathAttribute: record.path, gatewayStatusAttribute: record.status, "bytes_received": record.in,
			"bytes_sent": record.out, "response_duration": record.firstByte,
		})
	}
	got, err := f.client.QueryRequestMetrics(
		t.Context(),
		f.requestMetrics(testBucketID),
		map[string][]string{testBucketID: {testBucketName}},
		MetricsFilter{},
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
	if bucket.GetPath() != "" || bucket.GetResourceId() != testBucketID ||
		!slices.Equal(counts, []uint64{3, 1, 1, 100, 550}) {
		t.Fatalf("bucket = %v, want 3 requests, 1 client and 1 server error, 100 bytes in and 550 out", bucket)
	}
	if bucket.GetTtfbP50Millis() < 4 || bucket.GetTtfbP95Millis() > 8 {
		t.Fatalf("time to first byte p50 %v p95 %v, want within the 4 and 8 recorded",
			bucket.GetTtfbP50Millis(), bucket.GetTtfbP95Millis())
	}
}

func TestRequestMetricsOfServicesAloneSkipBucketTraffic(t *testing.T) {
	f := newQueryFixture(t)
	f.insertGatewayLog(t, tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID), map[string]string{
		gatewayPathAttribute: "/a", gatewayStatusAttribute: "404", "bytes_sent": "500", "response_duration": "4",
	})
	got, err := f.client.QueryRequestMetrics(
		t.Context(),
		f.requestMetrics(testResourceID),
		nil,
		MetricsFilter{},
		testRequestLimits,
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.GetBuckets()) != 1 || got.GetBuckets()[0].GetRequests() != 1 ||
		got.GetBuckets()[0].GetClientErrors() != 0 || got.GetBuckets()[0].GetBytesOut() != 0 {
		t.Fatalf("buckets = %v, want 1 request without bucket traffic", got.GetBuckets())
	}
}

// bucketRecord is the resource of a record the gateway's shared S3 route writes: no workspace, and the
// bucket's name as resource.
func bucketRecord(name string) map[string]string {
	return map[string]string{
		componentAttribute:    gatewayComponent,
		retentionAttributeKey: "7",
		resourceAttributeKey:  name,
	}
}

func TestRequestMetricsReadBucketsByNameAndKeepResourcesApart(t *testing.T) {
	f := newQueryFixture(t)
	shared := bucketRecord
	for _, attrs := range []map[string]string{
		shared(testBucketName),
		shared(testBucketName),
		shared(testBucketOther),
		shared("third-0a1b2c3d"),
		// A workspace's own record never counts toward a bucket, whatever resource it names.
		tenantAttributes(testOtherWorkspaceID, "", testBucketName),
		tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID),
	} {
		f.insertGatewayLog(
			t,
			attrs,
			map[string]string{gatewayPathAttribute: testObjectPath, gatewayStatusAttribute: "200"},
		)
	}
	req := f.requestMetrics(testResourceID, testBucketID, testOtherBucketID)
	names := map[string][]string{testBucketID: {testBucketName}, testOtherBucketID: {testBucketOther}}
	got, err := f.client.QueryRequestMetrics(t.Context(), req, names, MetricsFilter{}, testRequestLimits)
	if err != nil {
		t.Fatal(err)
	}
	requests := map[string]uint64{}
	for _, bucket := range got.GetBuckets() {
		requests[bucket.GetResourceId()] += bucket.GetRequests()
	}
	if !maps.Equal(requests, map[string]uint64{testResourceID: 1, testBucketID: 2, testOtherBucketID: 1}) {
		t.Fatalf("requests by resource = %v, want the service's 1 and each bucket's own", requests)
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
	req.WorkspaceID, req.EnvironmentID = systemtenant.WorkspaceID, ""
	req.ResourceIDs, req.ByBucket = []string{testBucketName}, true
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || series[0].GetResourceId() != testBucketName || len(series[0].GetPoints()) != 1 ||
		series[0].GetPoints()[0].GetValue() != 7 {
		t.Fatalf("series = %v, want the bucket's own gauge, 7, under its name", series)
	}
}

func (f *queryFixture) requestMetrics(resources ...string) *observabilityv1.QueryRequestMetricsRequest {
	return &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: testWorkspaceID, EnvironmentId: testEnvironmentID, ResourceIds: resources,
		StartTime: timestamppb.New(f.start), EndTime: timestamppb.New(f.end), IntervalSeconds: 3600,
		CombinePaths: true,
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

func TestLogsReadBucketsByNameUnderTheirResourceID(t *testing.T) {
	f := newQueryFixture(t)
	for _, attrs := range []map[string]string{
		bucketRecord(testBucketName),
		bucketRecord(testBucketOther),
		// A workspace's own record never counts toward a bucket, whatever resource it names.
		tenantAttributes(testOtherWorkspaceID, "", testBucketName),
	} {
		f.insertGatewayLog(
			t,
			attrs,
			map[string]string{gatewayPathAttribute: testObjectPath, gatewayStatusAttribute: "200"},
		)
	}
	query := LogQuery{
		WorkspaceID: testWorkspaceID, EnvironmentID: testEnvironmentID, ResourceIDs: []string{testBucketID},
		BucketNames: map[string][]string{testBucketID: {testBucketName}},
		Start:       f.start.Add(-time.Minute), End: f.end, Limit: 10,
	}
	logs, err := f.client.QueryLogs(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := f.client.QueryTailLogPage(t.Context(), query, NewTailCursor(TailLogs, query.Start))
	if err != nil {
		t.Fatal(err)
	}
	for name, entries := range map[string][]*observabilityv1.LogEntry{"logs": logs.GetEntries(), "tail": tail.Entries} {
		if len(entries) != 1 || entries[0].GetResourceId() != testBucketID {
			t.Fatalf("%s = %v, want the bucket's one line under its resource ID", name, entries)
		}
	}
}

func TestLogsReadABucketInEveryEnvironmentUnderOneResourceID(t *testing.T) {
	f := newQueryFixture(t)
	// The same bucket resource holds one S3 bucket per environment.
	for _, name := range []string{testBucketName, testBucketOther} {
		f.insertGatewayLog(
			t,
			bucketRecord(name),
			map[string]string{gatewayPathAttribute: testObjectPath, gatewayStatusAttribute: "200"},
		)
	}
	logs, err := f.client.QueryLogs(t.Context(), LogQuery{
		WorkspaceID: testWorkspaceID, ResourceIDs: []string{testBucketID},
		BucketNames: map[string][]string{testBucketID: {testBucketName, testBucketOther}},
		Start:       f.start.Add(-time.Minute), End: f.end, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs.GetEntries()) != 2 || logs.GetEntries()[0].GetResourceId() != testBucketID ||
		logs.GetEntries()[1].GetResourceId() != testBucketID {
		t.Fatalf("logs = %v, want both environments' lines under the bucket's resource ID", logs.GetEntries())
	}
}

func TestABucketInEveryEnvironmentCountsOnceUnderItsResourceID(t *testing.T) {
	f := newQueryFixture(t)
	// The same bucket resource holds one S3 bucket per environment.
	for _, name := range []string{testBucketName, testBucketOther} {
		f.insertGatewayLog(
			t,
			bucketRecord(name),
			map[string]string{gatewayPathAttribute: testObjectPath, gatewayStatusAttribute: "200"},
		)
	}
	buckets := map[string][]string{testBucketID: {testBucketName, testBucketOther}}
	histogram, err := f.client.QueryLogBuckets(t.Context(), LogQuery{
		WorkspaceID: testWorkspaceID, BucketNames: buckets, Start: f.start.Add(-time.Minute), End: f.end,
	}, 3600, observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_RESOURCE)
	if err != nil {
		t.Fatal(err)
	}
	var counts []uint64
	for _, bucket := range histogram.GetBuckets() {
		if bucket.GetResourceId() == testBucketID {
			counts = append(counts, bucket.GetCount())
		}
	}
	if !slices.Equal(counts, []uint64{2}) {
		t.Fatalf("bucket log counts = %v, want one interval with both environments' 2 lines", counts)
	}
	request := f.requestMetrics()
	request.EnvironmentId = ""
	requests, err := f.client.QueryRequestMetrics(t.Context(), request, buckets, MetricsFilter{}, testRequestLimits)
	if err != nil {
		t.Fatal(err)
	}
	var totals []uint64
	for _, bucket := range requests.GetBuckets() {
		if bucket.GetResourceId() == testBucketID {
			totals = append(totals, bucket.GetRequests())
		}
	}
	if !slices.Equal(totals, []uint64{2}) {
		t.Fatalf("bucket requests = %v, want one interval with both environments' 2 requests", totals)
	}
}

func TestLogReadsTakeMoreBucketNamesThanTheQueryTextHolds(t *testing.T) {
	f := newQueryFixture(t)
	f.insertGatewayLog(t, bucketRecord(testBucketName), map[string]string{gatewayPathAttribute: testObjectPath})
	// 30,000 names of 63 characters are about 2 MB, eight times ClickHouse's 256 KiB max_query_size.
	names := make([]string, 0, 30001)
	names = append(names, testBucketName)
	for i := range 30000 {
		names = append(names, fmt.Sprintf("%063d", i))
	}
	buckets := map[string][]string{testBucketID: names}
	query := LogQuery{
		WorkspaceID: testWorkspaceID, BucketNames: buckets, Start: f.start.Add(-time.Minute), End: f.end, Limit: 10,
	}
	logs, err := f.client.QueryLogs(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(logs.GetEntries(), func(entry *observabilityv1.LogEntry) bool {
		return entry.GetResourceId() == testBucketID
	}) {
		t.Fatalf("logs = %v, want the bucket's line", logs.GetEntries())
	}
	if _, err = f.client.QueryTailLogPage(t.Context(), query, NewTailCursor(TailLogs, query.Start)); err != nil {
		t.Fatalf("tail: %v", err)
	}
	if _, err = f.client.QueryLogBuckets(t.Context(), query, 3600,
		observabilityv1.LogBucketGroup_LOG_BUCKET_GROUP_RESOURCE); err != nil {
		t.Fatalf("log counts: %v", err)
	}
	_, err = f.client.QueryRequestMetrics(t.Context(), f.requestMetrics(), buckets, MetricsFilter{}, testRequestLimits)
	if err != nil {
		t.Fatalf("request metrics: %v", err)
	}
}

func TestBucketUsageReadsEachBucketsLatestSizeInTheWindow(t *testing.T) {
	f := newQueryFixture(t)
	now := time.Now().Truncate(time.Second)
	system := map[string]string{workspaceAttributeKey: systemtenant.WorkspaceID, retentionAttributeKey: "1"}
	tenant := map[string]string{workspaceAttributeKey: testWorkspaceID, retentionAttributeKey: "1"}
	for _, sample := range []struct {
		resource map[string]string
		bucket   string
		metric   string
		age      time.Duration
		value    float64
		flags    uint32
	}{
		{system, testBucketName, BucketUsageMetrics[0], 10 * time.Minute, 5, 0},
		{system, testBucketName, BucketUsageMetrics[0], time.Minute, 7, 0},
		{system, testBucketName, BucketUsageMetrics[0], 0, 0, noRecordedValueFlag},
		{system, testBucketName, BucketUsageMetrics[1], 0, 900, 0},
		{system, testBucketOther, BucketUsageMetrics[0], time.Hour, 100, 0},
		{tenant, "tenant-0a1b2c3d", BucketUsageMetrics[0], 0, 3, 0},
	} {
		if err := f.conn.Exec(t.Context(),
			"INSERT INTO otel_metrics_gauge (ResourceAttributes, Attributes, MetricName, TimeUnix, Value, Flags) "+
				"VALUES (?, ?, ?, ?, ?, ?)",
			sample.resource, map[string]string{BucketAttribute: sample.bucket}, sample.metric, now.Add(-sample.age),
			sample.value, sample.flags,
		); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.client.BucketUsage(t.Context(), now.Add(-15*time.Minute), now)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{testBucketName: 7}; !maps.Equal(got, want) {
		t.Fatalf("usage = %v, want %v: the system tenant's latest recorded size in the window", got, want)
	}
}
