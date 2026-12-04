package clickhouse

import (
	"math"
	"testing"
	"time"
)

const zeroSide = "zero"

func TestNativeHistogramRatesAndLatencySurviveLayoutChanges(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	attrs["k8s.pod.uid"] = "controller-a"
	for _, sample := range []struct {
		at            time.Time
		scale, offset int32
		counts        []uint64
		count         uint64
	}{
		{start, 1, 0, []uint64{10}, 10},
		{start.Add(time.Minute), 0, -1, []uint64{1, 12, 8}, 21},
	} {
		err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
   (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,PositiveOffset,
    PositiveBucketCounts,Count,AggregationTemporality)
   VALUES (?,?,?,?,?,?,?,?,2)`, attrs, "native_latency", start.Add(-time.Hour), sample.at,
			sample.scale, sample.offset, sample.counts, sample.count)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.IntervalSeconds = "native_latency", 60
	for _, check := range []struct {
		aggregation string
		want        float64
	}{
		{"rate", 11.0 / 60}, {medianAggregation, 2.625}, {"p99", 3.9725},
	} {
		req.Aggregation = check.aggregation
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 {
			t.Fatalf("%s: %v", check.aggregation, series)
		}
		got := series[0].GetPoints()[0].GetValue()
		t.Logf(
			"native_latency %s = %.8f (two cumulative samples: count 10 -> 21 over 60s, scale 1 -> 0)",
			check.aggregation,
			got,
		)
		if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-check.want) > 1e-8 {
			t.Fatalf("%s = %g, want %g", check.aggregation, got, check.want)
		}
	}
	// Filters still isolate the tenant through both histogram encodings.
	req.WorkspaceId = testOtherWorkspaceID
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 0 {
		t.Fatalf("other workspace saw native latency: %v", series)
	}
}

func TestNativeHistogramPercentilesKeepOuterBucketBoundaries(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	for _, side := range []string{"positive", "negative", zeroSide} {
		positiveCounts, negativeCounts := []uint64{20}, []uint64{}
		metric, want := side+"_native", 1.5
		var zeroCount uint64
		if side == "negative" {
			want = -1.5
			positiveCounts, negativeCounts = negativeCounts, positiveCounts
		}
		if side == zeroSide {
			positiveCounts, zeroCount, want = []uint64{}, 20, 0
		}
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,PositiveBucketCounts,
 NegativeBucketCounts,ZeroCount,Count,AggregationTemporality)
 VALUES (?,?,?,?,0,?,?,?,20,1)`,
			attrs, metric, start, start.Add(30*time.Second), positiveCounts, negativeCounts, zeroCount); err != nil {
			t.Fatal(err)
		}
		req := metricsRequest(start, start.Add(time.Minute))
		req.MetricName, req.Aggregation, req.IntervalSeconds = metric, medianAggregation, 60
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != want {
			t.Fatalf("%s median=%v, want %g within the first populated bucket", metric, series, want)
		}
	}
}

func TestHistogramZeroPointMassDoesNotFlattenFiniteNegativeBuckets(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	end := start.Add(30 * time.Second)
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	const metric = "zero_mass"
	if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,ExplicitBounds,BucketCounts,Count,AggregationTemporality)
 VALUES (?,?,?,?,[-1,0],[0,20,0],20,1)`, attrs, metric, start, end); err != nil {
		t.Fatal(err)
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation, req.IntervalSeconds = metric, medianAggregation, 60
	check := func(want float64) {
		t.Helper()
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != want {
			t.Fatalf("%s zero-bound estimate=%v, want %g", req.GetAggregation(), series, want)
		}
	}
	check(-0.5)
	if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,ZeroCount,Count,AggregationTemporality)
 VALUES (?,?,?,?,0,10,10,1)`, attrs, metric, start, end); err != nil {
		t.Fatal(err)
	}
	check(-0.25)
	req.Aggregation = "p95"
	check(0)
}

func TestNativeHistogramPercentilesCombineDisjointStreams(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	for _, sample := range []struct {
		pod    string
		offset int32
		counts []uint64
		zero   uint64
	}{
		{"low", 0, []uint64{20}, 0},
		{"high", 2, []uint64{20}, 0},
		{zeroSide, 0, nil, 10},
	} {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute] = testRegion
		attrs["k8s.pod.uid"] = sample.pod
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,PositiveOffset,
 PositiveBucketCounts,ZeroCount,Count,AggregationTemporality)
 VALUES (?,?,?,?,0,?,?,?,?,1)`, attrs, "disjoint_native", start, start.Add(30*time.Second),
			sample.offset, sample.counts, sample.zero, uint64(len(sample.counts))*20+sample.zero); err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.IntervalSeconds = "disjoint_native", 60
	for _, check := range []struct {
		aggregation string
		want        float64
	}{
		{medianAggregation, 1.75}, {"p95", 7.5},
	} {
		req.Aggregation = check.aggregation
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 {
			t.Fatalf("%s: %v", check.aggregation, series)
		}
		got := series[0].GetPoints()[0].GetValue()
		t.Logf("disjoint native streams %s = %g, want %g", check.aggregation, got, check.want)
		if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-check.want) > 1e-8 {
			t.Fatalf("%s = %g, want %g", check.aggregation, got, check.want)
		}
	}
}
