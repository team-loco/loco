package clickhouse

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	zeroSide     = "zero"
	highQuantile = "p99"
)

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
		{rateAggregation, 11.0 / 60}, {medianAggregation, 2.625}, {highQuantile, 3.9725},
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
	req.Aggregation = trafficQuantile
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

func TestNativeHistogramSparseHighResolutionStreams(t *testing.T) {
	for _, cumulative := range []bool{false, true} {
		for _, negative := range []bool{false, true} {
			t.Run(fmt.Sprintf("cumulative=%t/negative=%t", cumulative, negative), func(t *testing.T) {
				f := newQueryFixture(t)
				start := f.start.Truncate(time.Minute)
				const metric = "sparse_native"
				for _, offset := range []int32{0, 1048576} {
					attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
					attrs[regionAttribute] = testRegion
					attrs["k8s.pod.uid"] = strconv.FormatInt(int64(offset), 10)
					insert := func(sampleStart, at time.Time, count uint64, temporality int32) {
						t.Helper()
						positiveCounts, negativeCounts := []uint64{count}, []uint64{}
						if negative {
							positiveCounts, negativeCounts = negativeCounts, positiveCounts
						}
						if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,PositiveOffset,PositiveBucketCounts,
 NegativeOffset,NegativeBucketCounts,Count,AggregationTemporality)
 VALUES (?,?,?,?,20,?,?,?,?,?,?)`, attrs, metric, sampleStart, at,
							offset, positiveCounts, offset, negativeCounts, count, temporality); err != nil {
							t.Fatal(err)
						}
					}
					if cumulative {
						insert(start.Add(-time.Hour), start, 10, 2)
						insert(start.Add(-time.Hour), start.Add(time.Minute), 30, 2)
					} else {
						insert(start, start.Add(time.Minute), 20, 1)
					}
				}
				req := metricsRequest(start, start.Add(time.Minute))
				req.MetricName, req.IntervalSeconds = metric, 60
				width := math.Exp2(1.0/1048576) - 1
				wants := []float64{1 + width, 2 + 1.8*width, 2 + 1.96*width}
				if negative {
					wants = []float64{-2, -1 - 0.1*width, -1 - 0.02*width}
				}
				for i, aggregation := range []string{medianAggregation, trafficQuantile, highQuantile, rateAggregation} {
					req.Aggregation = aggregation
					want := 40.0 / 60
					if i < len(wants) {
						want = wants[i]
					}
					before := time.Now()
					series, err := f.client.QueryMetrics(t.Context(), req)
					if err != nil {
						t.Fatal(err)
					}
					if len(series) != 1 || len(series[0].GetPoints()) != 1 {
						t.Fatalf("%s: %v", aggregation, series)
					}
					got := series[0].GetPoints()[0].GetValue()
					t.Logf("%s = %.12g, want %.12g (%s)", aggregation, got, want, time.Since(before))
					if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-want) > 1e-10 {
						t.Fatalf("%s = %.12g, want %.12g", aggregation, got, want)
					}
				}
				// Check bucket mass through normalization and cumulative subtraction, not just Count rates.
				stages := trafficStages("traffic", req, histogramBuckets, "MetricName = '"+metric+"'", "true")
				query := "WITH " + strings.Join(stages, ",\n") +
					fmt.Sprintf(
						" SELECT sum(Total) FROM traffic_totals SETTINGS max_execution_time = %d",
						int(testQueryTimeout.Seconds()),
					)
				var count float64
				if err := f.conn.QueryRow(t.Context(), query).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 40 {
					t.Fatalf("normalized observation count = %g, want 40", count)
				}
			})
		}
	}
}

func TestNativeHistogramGapsRetainExplicitBoundaries(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	const metric = "mixed_gap_latency"
	attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
	attrs[regionAttribute] = testRegion
	for _, offset := range []int32{0, 3} {
		attrs["k8s.pod.uid"] = strconv.FormatInt(int64(offset), 10)
		if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_exponential_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,Scale,PositiveOffset,
 PositiveBucketCounts,Count,AggregationTemporality)
 VALUES (?,?,?,?,0,?,[20],20,1)`, attrs, metric, start, start.Add(time.Minute), offset); err != nil {
			t.Fatal(err)
		}
	}
	attrs["k8s.pod.uid"] = "explicit-stream"
	if err := f.conn.Exec(t.Context(), `INSERT INTO otel_metrics_histogram
 (ResourceAttributes,MetricName,StartTimeUnix,TimeUnix,ExplicitBounds,BucketCounts,Count,AggregationTemporality)
 VALUES (?,?,?,?,[0,4],[0,20,20],40,1)`, attrs, metric, start, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.IntervalSeconds = metric, 60
	for _, aggregation := range []string{medianAggregation, trafficQuantile, highQuantile, rateAggregation} {
		req.Aggregation = aggregation
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(series) != 1 || len(series[0].GetPoints()) != 1 {
			t.Fatalf("%s series=%v", aggregation, series)
		}
		got, want := series[0].GetPoints()[0].GetValue(), 4.0
		if aggregation == rateAggregation {
			want = 80.0 / 60
		}
		t.Logf("mixed native gap/explicit: %s=%g, want %g", aggregation, got, want)
		if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-want) > 1e-10 {
			t.Fatalf("%s=%g, want %g", aggregation, got, want)
		}
	}
	stages := trafficStages("traffic", req, histogramBuckets, "MetricName='"+metric+"'", "true")
	var mass float64
	if err := f.conn.QueryRow(t.Context(), "WITH "+strings.Join(stages, ",")+" SELECT sum(Total) FROM traffic_totals").
		Scan(&mass); err != nil {
		t.Fatal(err)
	}
	if mass != 80 {
		t.Fatalf("normalized mass=%g, want 80", mass)
	}
}
