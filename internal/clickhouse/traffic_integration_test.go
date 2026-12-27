package clickhouse

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

func TestGatewayRatesAndLatency(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	for _, sample := range []struct {
		at               int
		value            float64
		temporality      int32
		pod, environment string
	}{
		{-10, 100, 2, "a", testEnvironmentID},
		{10, 120, 2, "a", testEnvironmentID},
		{30, 5, 2, "a", testEnvironmentID},
		{50, 25, 2, "a", testEnvironmentID},
		{10, 10, 1, "b", testEnvironmentID},
		{30, 20, 1, "b", testEnvironmentID},
		{50, 20, 1, "b", testEnvironmentID},
		{10, 9999, 1, "b", testOtherEnvironmentID},
	} {
		resourceAttrs := tenantAttributes(testWorkspaceID, sample.environment, testResourceID)
		resourceAttrs[regionAttribute], resourceAttrs["k8s.pod.uid"] = testRegion, sample.pod
		pointStart := start.Add(-time.Hour)
		if sample.temporality == 1 {
			pointStart = start.Add(time.Duration(sample.at-20) * time.Second)
		}
		err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, "+
				"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, ?, true)",
			resourceAttrs,
			counterMetric,
			pointStart,
			start.Add(time.Duration(sample.at)*time.Second),
			sample.value,
			sample.temporality,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation, req.IntervalSeconds = counterMetric, rateAggregation, 60
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	// The first scrape interval overlaps the window by half; the reset contributes five.
	want := (10.0 + 5 + 20 + 5 + 20 + 20) / 60
	if len(series) != 1 || len(series[0].GetPoints()) != 1 ||
		math.Abs(series[0].GetPoints()[0].GetValue()-want) > 1e-9 {
		t.Fatalf("rates = %v, want %v", series, want)
	}
	for _, sample := range []struct {
		env         string
		counts      []uint64
		temporality int32
		pod         string
		at          int
	}{
		{testEnvironmentID, []uint64{80, 10, 10}, 2, "a", -10},
		{testEnvironmentID, []uint64{90, 20, 10}, 2, "a", 10},
		{testEnvironmentID, []uint64{10, 10, 0}, 1, "b", 10},
		{testOtherEnvironmentID, []uint64{0, 0, 9999}, 1, "c", 10},
	} {
		resourceAttrs := tenantAttributes(testWorkspaceID, sample.env, testResourceID)
		resourceAttrs[regionAttribute], resourceAttrs["k8s.pod.uid"] = testRegion, sample.pod
		pointStart := start.Add(-time.Hour)
		if sample.temporality == 1 {
			pointStart = start.Add(-10 * time.Second)
		}
		err = f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_histogram (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, "+
				"BucketCounts, ExplicitBounds, AggregationTemporality) VALUES (?, ?, ?, ?, ?, ?, ?)",
			resourceAttrs,
			"cluster.upstream_rq_time",
			pointStart,
			start.Add(time.Duration(sample.at)*time.Second),
			sample.counts,
			[]float64{100, 200},
			sample.temporality,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	req.MetricName, req.Aggregation = histogramMetric, trafficQuantile
	series, err = f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || math.Abs(series[0].GetPoints()[0].GetValue()-190) > 1e-9 {
		t.Fatalf("p95 = %v, want 190", series)
	}
}

func TestIncreaseSumsWholeCounterIncrements(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	type sample struct {
		at, startAt int
		value       float64
		temporality int32
		pod, region string
	}
	insert := func(s sample) {
		t.Helper()
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute], attrs["k8s.pod.uid"] = s.region, s.pod
		err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, "+
				"AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, ?, true)",
			attrs, counterMetric, start.Add(time.Duration(s.startAt)*time.Second),
			start.Add(time.Duration(s.at)*time.Second), s.value, s.temporality,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	const before, otherRegion = -3600, "us-va-1"
	query := func(aggregation string, from, to int) map[string][]float64 {
		t.Helper()
		req := metricsRequest(start.Add(time.Duration(from)*time.Second), start.Add(time.Duration(to)*time.Second))
		req.MetricName, req.Aggregation, req.IntervalSeconds = counterMetric, aggregation, 60
		req.Region, req.ByRegion = "", true
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string][]float64{}
		for _, s := range series {
			region := s.GetLabels()[regionAttribute]
			for _, point := range s.GetPoints() {
				values[region] = append(values[region], point.GetValue())
			}
		}
		return values
	}
	// Three requests between samples 6s before and 44s into the window: a rate counts 44/50 of them.
	insert(
		sample{at: -6, startAt: before, value: 100, temporality: cumulativeTemporality, pod: "a", region: testRegion},
	)
	insert(
		sample{at: 44, startAt: before, value: 103, temporality: cumulativeTemporality, pod: "a", region: testRegion},
	)
	if got := query(rateAggregation, 0, 60)[testRegion]; len(got) != 1 || math.Abs(got[0]*60-2.64) > 1e-9 {
		t.Fatalf("rate = %v, want 0.044/s", got)
	}
	if got, want := query(increaseAggregation, 0, 60)[testRegion], []float64{3}; !slices.Equal(got, want) {
		t.Fatalf("increase = %v, want %v", got, want)
	}
	for _, s := range []sample{
		// A lower count resets: the new accumulation counts whole, then continues.
		{at: 54, startAt: before, value: 2, temporality: cumulativeTemporality, pod: "a", region: testRegion},
		{at: 70, startAt: before, value: 7, temporality: cumulativeTemporality, pod: "a", region: testRegion},
		{at: 30, startAt: 20, value: 4, temporality: deltaTemporality, pod: "b", region: testRegion},
		// A sample on the boundary of two windows counts only in the later one.
		{at: -30, startAt: before, value: 10, temporality: cumulativeTemporality, pod: "c", region: testRegion},
		{at: 60, startAt: before, value: 16, temporality: cumulativeTemporality, pod: "c", region: testRegion},
		// A new start time resets even when the count does not drop.
		{at: -20, startAt: before, value: 50, temporality: cumulativeTemporality, pod: "d", region: testRegion},
		{at: 80, startAt: 65, value: 50, temporality: cumulativeTemporality, pod: "d", region: testRegion},
		// A stream that starts inside the window counts its first sample; one that started before does not.
		{at: 100, startAt: 70, value: 9, temporality: cumulativeTemporality, pod: "e", region: testRegion},
		{at: 100, startAt: before, value: 1000, temporality: cumulativeTemporality, pod: "f", region: testRegion},
		{at: -10, startAt: before, value: 0, temporality: cumulativeTemporality, pod: "g", region: otherRegion},
		{at: 30, startAt: before, value: 7, temporality: cumulativeTemporality, pod: "g", region: otherRegion},
	} {
		insert(s)
	}
	first, second, whole := query(increaseAggregation, 0, 60), query(increaseAggregation, 60, 120),
		query(increaseAggregation, 0, 120)
	for _, check := range []struct {
		name string
		got  map[string][]float64
		want map[string][]float64
	}{
		{"first minute", first, map[string][]float64{testRegion: {3 + 2 + 4}, otherRegion: {7}}},
		{"second minute", second, map[string][]float64{testRegion: {5 + 6 + 50 + 9}}},
		{"both minutes", whole, map[string][]float64{testRegion: {3 + 2 + 4, 5 + 6 + 50 + 9}, otherRegion: {7}}},
	} {
		if !maps.EqualFunc(check.got, check.want, slices.Equal[[]float64]) {
			t.Fatalf("%s increase = %v, want %v", check.name, check.got, check.want)
		}
	}
}

func TestGatewayRatesFilterResponseClass(t *testing.T) {
	f := newQueryFixture(t)
	for _, class := range []string{"2", "5"} {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute] = testRegion
		err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_sum (ResourceAttributes, Attributes, MetricName, StartTimeUnix, TimeUnix, "+
				"Value, AggregationTemporality, IsMonotonic) VALUES (?, ?, ?, ?, ?, ?, 1, true)",
			attrs,
			map[string]string{"envoy.response_code_class": class},
			"cluster.upstream_rq_xx",
			f.start,
			f.start.Add(time.Minute),
			60.0,
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(f.start, f.start.Add(time.Minute))
	req.MetricName, req.Aggregation = "cluster.upstream_rq_xx", rateAggregation
	req.Attributes = map[string]string{"envoy.response_code_class": "5"}
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || len(series[0].GetPoints()) != 1 || series[0].GetPoints()[0].GetValue() != 1 {
		t.Fatalf("5xx rate = %v, want 1/s", series)
	}
}

// Server-fault status codes of rpc.server.call.duration.
const (
	internalCode    = "INTERNAL"
	unavailableCode = "UNAVAILABLE"
)

func TestRateCountsHistogramObservationsWithMatchingAttributes(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	for _, sample := range []struct {
		status string
		at     int
		count  uint64
	}{
		{internalCode, -10, 100},
		{internalCode, 50, 160},
		{unavailableCode, -10, 0},
		{unavailableCode, 50, 60},
		{"NOT_FOUND", -10, 0},
		{"NOT_FOUND", 50, 6000},
	} {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute] = testRegion
		err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_histogram (ResourceAttributes, Attributes, MetricName, StartTimeUnix, "+
				"TimeUnix, Count, BucketCounts, ExplicitBounds, AggregationTemporality) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 2)",
			attrs,
			map[string]string{"rpc.response.status_code": sample.status},
			"rpc.server.call.duration",
			start.Add(-time.Hour),
			start.Add(time.Duration(sample.at)*time.Second),
			sample.count,
			[]uint64{sample.count},
			[]float64{},
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation, req.IntervalSeconds = "rpc.server.call.duration", rateAggregation, 60
	req.AttributeIn = []*observabilityv1.AttributeIn{
		{Key: "rpc.response.status_code", Values: []string{internalCode, unavailableCode}},
	}
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	// Each server fault adds sixty observations over the minute from ten seconds before the window,
	// fifty of them inside it.
	want := (50.0 + 50) / 60
	if len(series) != 1 || len(series[0].GetPoints()) != 1 ||
		math.Abs(series[0].GetPoints()[0].GetValue()-want) > 1e-9 {
		t.Fatalf("failed-call rate = %v, want %v/s", series, want)
	}
}

const (
	trafficQuantile   = "p95"
	medianAggregation = "p50"
	histogramMetric   = "cluster.upstream_rq_time"
)

// trafficSample is one accumulating sample of the test resource; stream names its pod.
type trafficSample struct {
	stream         string
	start, end     time.Time
	temporality    int32
	counts, bounds []float64
}

// insertTraffic writes samples as monotonic sums of their one count, or as histograms, with start
// times exact to the nanosecond.
func (f *queryFixture) insertTraffic(t *testing.T, metric string, histogram bool, samples ...trafficSample) {
	t.Helper()
	for _, sample := range samples {
		attrs := tenantAttributes(testWorkspaceID, testEnvironmentID, testResourceID)
		attrs[regionAttribute], attrs["k8s.pod.uid"] = testRegion, sample.stream
		var err error
		if histogram {
			counts := make([]uint64, len(sample.counts))
			total := uint64(0)
			for i, count := range sample.counts {
				counts[i] = uint64(count)
				total += counts[i]
			}
			err = f.conn.Exec(
				t.Context(),
				"INSERT INTO otel_metrics_histogram (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, "+
					"Count, BucketCounts, ExplicitBounds, AggregationTemporality) "+
					"VALUES (?, ?, fromUnixTimestamp64Nano(?), ?, ?, ?, ?, ?)",
				attrs,
				metric,
				sample.start.UnixNano(),
				sample.end,
				total,
				counts,
				append([]float64{}, sample.bounds...),
				sample.temporality,
			)
		} else {
			err = f.conn.Exec(
				t.Context(),
				"INSERT INTO otel_metrics_sum (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, Value, "+
					"AggregationTemporality, IsMonotonic) VALUES (?, ?, fromUnixTimestamp64Nano(?), ?, ?, ?, true)",
				attrs, metric, sample.start.UnixNano(), sample.end, sample.counts[0], sample.temporality,
			)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (f *queryFixture) trafficSeries(
	t *testing.T,
	req *MetricsQuery,
) []*observabilityv1.MetricSeries {
	t.Helper()
	series, err := f.client.QueryMetrics(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return series
}

func TestTrafficBucketsUseUnixEpochAlignment(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	f.insertTraffic(t, counterMetric, false, trafficSample{
		stream: "a", start: start, end: start.Add(10 * time.Second), temporality: 1, counts: []float64{10},
	})
	req := metricsRequest(start, start.Add(10*time.Second))
	req.MetricName, req.Aggregation, req.IntervalSeconds = counterMetric, rateAggregation, 7
	series := f.trafficSeries(t, req)
	want := time.Unix(start.Unix()/7*7, 0)
	if len(series) != 1 || !series[0].GetPoints()[0].GetTimestamp().AsTime().Equal(want) {
		t.Fatalf("bucket alignment = %v, want first bucket %v", series, want)
	}
	for _, point := range series[0].GetPoints() {
		if math.Abs(point.GetValue()-1) > 1e-9 {
			t.Fatalf("partial bucket rate = %v, want 1", point.GetValue())
		}
	}
}

func TestTrafficCountsRestartBeforeRangeWithKnownPredecessor(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	f.insertTraffic(t, counterMetric, false,
		trafficSample{stream: "a", start: start.Add(-time.Hour), end: start.Add(-20 * time.Second),
			temporality: 2, counts: []float64{1000}},
		trafficSample{stream: "a", start: start.Add(-10 * time.Second), end: start.Add(10 * time.Second),
			temporality: 2, counts: []float64{20}},
	)
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation = counterMetric, rateAggregation
	series := f.trafficSeries(t, req)
	if len(series) != 1 || math.Abs(series[0].GetPoints()[0].GetValue()-(20.0/3)/60) > 1e-9 {
		t.Fatalf("restart rate = %v, want (20 / 30s) * 10s / 60s", series)
	}
}

func TestTrafficHistogramsMergeAtCommonBounds(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	f.insertTraffic(t, histogramMetric, true,
		trafficSample{stream: "a", start: start, end: start.Add(time.Minute), temporality: 1,
			counts: []float64{0, 10, 0}, bounds: []float64{10, 20}},
		trafficSample{stream: "b", start: start, end: start.Add(time.Minute), temporality: 1,
			counts: []float64{10, 0}, bounds: []float64{20}},
	)
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation = histogramMetric, trafficQuantile
	series := f.trafficSeries(t, req)
	if len(series) != 1 || math.Abs(series[0].GetPoints()[0].GetValue()-19) > 1e-9 {
		t.Fatalf("p95 at shared 20ms boundary = %v, want 19ms", series)
	}
}

func TestTrafficHistogramsWithoutSharedFiniteBoundsHaveNoQuantile(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	for i, bound := range []float64{10, 20} {
		f.insertTraffic(t, histogramMetric, true, trafficSample{
			stream: strconv.Itoa(i), start: start, end: start.Add(time.Minute), temporality: 1,
			counts: []float64{10, 0}, bounds: []float64{bound},
		})
	}
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation = histogramMetric, trafficQuantile
	if series := f.trafficSeries(t, req); len(series) != 0 {
		t.Fatalf("quantile without finite shared bounds = %v, want no estimate", series)
	}
}

func TestTrafficCumulativeRatesIgnoreImplausibleStartTimes(t *testing.T) {
	for _, changedStart := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed start %t", changedStart), func(t *testing.T) {
			f := newQueryFixture(t)
			start := f.start
			for i, value := range []float64{100, 120, 5} {
				accumulationStart := time.Unix(100, 0)
				if changedStart && i == 2 {
					accumulationStart = accumulationStart.Add(time.Second)
				}
				f.insertTraffic(t, counterMetric, false, trafficSample{
					stream: "a", start: accumulationStart, end: start.Add(time.Duration(i+1) * 10 * time.Second),
					temporality: 2, counts: []float64{value},
				})
			}
			req := metricsRequest(start, start.Add(time.Minute))
			req.MetricName, req.Aggregation, req.IntervalSeconds = counterMetric, rateAggregation, 10
			series := f.trafficSeries(t, req)
			if len(series) != 1 || len(series[0].GetPoints()) != 2 {
				t.Fatalf("rates = %v, want two intervals after the baseline", series)
			}
			for i, want := range []float64{2, .5} {
				point := series[0].GetPoints()[i]
				if math.Abs(point.GetValue()-want) > 1e-9 ||
					!point.GetTimestamp().AsTime().Equal(start.Add(time.Duration(i+1)*10*time.Second)) {
					t.Fatalf("point %d = %v, want %v/s over the previous scrape interval", i, point, want)
				}
			}
		})
	}
}

func TestTrafficCountsFirstEnvoyDelta(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	f.insertTraffic(t, counterMetric, false, trafficSample{
		stream: "a", start: time.Unix(0, start.UnixMicro()), end: start.Add(time.Minute),
		temporality: 1, counts: []float64{6},
	})
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation = counterMetric, rateAggregation
	series := f.trafficSeries(t, req)
	if len(series) != 1 || math.Abs(series[0].GetPoints()[0].GetValue()-.1) > 1e-9 {
		t.Fatalf("first delta rate = %v, want 6 requests over the minute since the sink started", series)
	}
}

func TestTrafficCumulativeHistogramsRestartOnAnyLowerBucketOrNewBounds(t *testing.T) {
	for name, bounds := range map[string][]float64{"lower bucket": {1, 2}, "new bounds": {1, 3}} {
		t.Run(name, func(t *testing.T) {
			f := newQueryFixture(t)
			start, accumulation := f.start, f.start.Add(-time.Hour)
			counts := []float64{40, 5, 10}
			if name == "new bounds" {
				counts = []float64{40, 15, 20}
			}
			f.insertTraffic(t, histogramMetric, true,
				trafficSample{stream: "a", start: accumulation, end: start.Add(-10 * time.Second), temporality: 2,
					counts: []float64{10, 10, 10}, bounds: []float64{1, 2}},
				trafficSample{stream: "a", start: accumulation, end: start.Add(50 * time.Second), temporality: 2,
					counts: counts, bounds: bounds},
			)
			req := metricsRequest(start, start.Add(time.Minute))
			req.MetricName, req.Aggregation = histogramMetric, medianAggregation
			series := f.trafficSeries(t, req)
			// The whole second sample counts: half its observations fall in the first bucket's 40.
			total := counts[0] + counts[1] + counts[2]
			if want := total / 2 / counts[0]; len(series) != 1 || len(series[0].GetPoints()) != 1 ||
				math.Abs(series[0].GetPoints()[0].GetValue()-want) > 1e-9 {
				t.Fatalf("p50 = %v, want %v", series, want)
			}
		})
	}
}

func TestTrafficCumulativeStreamsIgnorePredecessorsPastOneCollectionInterval(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start
	f.insertTraffic(t, counterMetric, false,
		trafficSample{stream: "a", start: start.Add(-time.Hour), end: start.Add(-limitLookback - time.Second),
			temporality: 2, counts: []float64{10}},
		trafficSample{stream: "a", start: start.Add(-time.Hour), end: start.Add(10 * time.Second),
			temporality: 2, counts: []float64{70}},
	)
	req := metricsRequest(start, start.Add(time.Minute))
	req.MetricName, req.Aggregation = counterMetric, rateAggregation
	if series := f.trafficSeries(t, req); len(series) != 0 {
		t.Fatalf("rates = %v, want none without a predecessor in the last collection interval", series)
	}
}

// An interval longer than the Unix time of the range's end leaves one epoch-aligned bucket, so a
// percentile covers the whole range.
func TestPercentileOverWholeRangeMergesHistograms(t *testing.T) {
	f := newQueryFixture(t)
	start := f.start.Truncate(time.Minute)
	const otherResourceID = "0b9d1c3e-7a51-4f4c-9d43-6f4f2b9f0a11"
	for _, sample := range []struct {
		resource string
		at       int
		counts   []uint64
	}{
		{testResourceID, 30, []uint64{100, 0, 0, 0}},
		{otherResourceID, 150, []uint64{0, 0, 10, 0}},
	} {
		resourceAttrs := tenantAttributes(testWorkspaceID, testEnvironmentID, sample.resource)
		resourceAttrs[regionAttribute] = testRegion
		err := f.conn.Exec(
			t.Context(),
			"INSERT INTO otel_metrics_histogram (ResourceAttributes, MetricName, StartTimeUnix, TimeUnix, "+
				"BucketCounts, ExplicitBounds, AggregationTemporality) VALUES (?, ?, ?, ?, ?, ?, 1)",
			resourceAttrs,
			histogramMetric,
			start.Add(time.Duration(sample.at-10)*time.Second),
			start.Add(time.Duration(sample.at)*time.Second),
			sample.counts,
			[]float64{100, 200, 400},
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := metricsRequest(start, start.Add(5*time.Minute))
	req.MetricName, req.Aggregation, req.IntervalSeconds = histogramMetric, trafficQuantile, math.MaxInt32
	req.ResourceIDs = []string{testResourceID, otherResourceID}
	percentiles := func(combine bool) map[string]float64 {
		t.Helper()
		req.CombineResources = combine
		series, err := f.client.QueryMetrics(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]float64{}
		for _, s := range series {
			if len(s.GetPoints()) != 1 {
				t.Fatalf("points = %v, want one", s.GetPoints())
			}
			values[s.GetResourceId()] = s.GetPoints()[0].GetValue()
		}
		return values
	}
	// 95% of the 110 merged requests is the 104.5th, 45% into the 200–400 ms bucket.
	if got := percentiles(true); len(got) != 1 || math.Abs(got[""]-290) > 1e-9 {
		t.Fatalf("combined p95 = %v, want 290", got)
	}
	want := map[string]float64{testResourceID: 95, otherResourceID: 390}
	got := percentiles(false)
	if !maps.EqualFunc(got, want, func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }) {
		t.Fatalf("p95 per resource = %v, want %v", got, want)
	}
}
