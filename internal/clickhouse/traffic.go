package clickhouse

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type trafficSample struct {
	resource, region, stream string
	group                    []string
	start, end               time.Time
	temporality              int32
	values, bounds           []float64
}

type trafficBucket struct {
	resource, region string
	group            groupKey
	rest             bool
	time             time.Time
}

// trafficSource is a table of accumulating samples and the counts each sample holds.
type trafficSource struct {
	table, values, bounds string
	// filter narrows the table to accumulating samples; empty when every sample accumulates.
	filter string
	// histogram marks bucket counts, which become percentiles instead of rates.
	histogram bool
}

const noBounds = "CAST([], 'Array(Float64)')"

var (
	// monotonicSums rate a counter's value.
	monotonicSums = trafficSource{table: "otel_metrics_sum", values: "[Value]", bounds: noBounds, filter: "IsMonotonic"}
	// histogramCounts rate how many observations a histogram took.
	histogramCounts = trafficSource{table: "otel_metrics_histogram", values: "[toFloat64(Count)]", bounds: noBounds}
	// histogramBuckets take percentiles of a histogram's observations.
	histogramBuckets = trafficSource{
		table:     "otel_metrics_histogram",
		values:    "arrayMap(x -> toFloat64(x), BucketCounts)",
		bounds:    "ExplicitBounds",
		histogram: true,
	}
)

func (c *Client) queryTrafficMetrics(
	ctx context.Context,
	req *observabilityv1.QueryMetricsRequest,
	source trafficSource,
) ([]*observabilityv1.MetricSeries, error) {
	b := &positionalBinder{}
	filters := metricsFilters(req, b)
	filters = append(filters, "MetricName = "+b.str(req.GetMetricName()),
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag))
	if source.filter != "" {
		filters = append(filters, source.filter)
	}
	table, values, bounds, histogram := source.table, source.values, source.bounds, source.histogram
	where := strings.Join(filters, " AND ")
	// The predecessor is needed even when the range starts between scrapes.
	columns := fmt.Sprintf(
		"ResourceId, %s AS SeriesGroup, %s AS Region, "+
			"toJSONString(tuple(mapSort(ResourceAttributes), ScopeName, ScopeVersion, "+
			"mapSort(ScopeAttributes), mapSort(Attributes), AggregationTemporality)) AS stream, "+
			"StartTimeUnix, TimeUnix, AggregationTemporality, %s, %s",
		groupColumn(req),
		metricRegionColumn(req),
		values,
		bounds,
	)
	query := fmt.Sprintf(`SELECT * FROM (
 SELECT %s FROM %s WHERE %s AND TimeUnix >= fromUnixTimestamp64Nano(?) AND TimeUnix <= fromUnixTimestamp64Nano(?)
 UNION ALL
 SELECT * FROM (SELECT %s FROM %s WHERE %s AND TimeUnix < fromUnixTimestamp64Nano(?)
 ORDER BY TimeUnix DESC LIMIT 1 BY stream)
 ) ORDER BY stream, TimeUnix SETTINGS max_execution_time = %d`,
		columns, table, where, columns, table, where, int(c.queryTimeout.Seconds()))
	queryArgs := append(
		slices.Clone(b.args),
		req.GetStartTime().AsTime().UnixNano(),
		req.GetEndTime().AsTime().UnixNano(),
	)
	queryArgs = append(queryArgs, b.args...)
	queryArgs = append(queryArgs, req.GetStartTime().AsTime().UnixNano())
	rows, err := c.query(ctx, "QueryTrafficMetrics", query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("query traffic metrics: %w", err)
	}
	defer rows.Close()
	buckets := make(map[trafficBucket]map[float64]float64)
	var previous trafficSample
	for rows.Next() {
		var sample trafficSample
		if err := rows.Scan(
			&sample.resource,
			&sample.group,
			&sample.region,
			&sample.stream,
			&sample.start,
			&sample.end,
			&sample.temporality,
			&sample.values,
			&sample.bounds,
		); err != nil {
			return nil, fmt.Errorf("scan traffic metric: %w", err)
		}
		if req.GetCombineResources() {
			sample.resource = ""
		}
		addTrafficSample(buckets, sample, previous, req, histogram)
		previous = sample
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate traffic metrics: %w", err)
	}
	if top := int(req.GetTopGroups()); top > 0 {
		buckets = foldRestGroups(buckets, top, histogram)
	}
	return trafficSeries(buckets, req, histogram), nil
}

// foldRestGroups keeps the top groups with the most counts over the range and sums every other
// group into one rest series, or drops them for histograms, whose buckets do not fold.
func foldRestGroups(
	buckets map[trafficBucket]map[float64]float64,
	top int,
	histogram bool,
) map[trafficBucket]map[float64]float64 {
	totals := map[groupKey]float64{}
	for key, counts := range buckets {
		for _, count := range counts {
			totals[key.group] += count
		}
	}
	groups := slices.Collect(maps.Keys(totals))
	slices.SortFunc(groups, func(a, b groupKey) int {
		if n := cmp.Compare(totals[b], totals[a]); n != 0 {
			return n
		}
		return slices.Compare(a[:], b[:])
	})
	kept := map[groupKey]bool{}
	for _, group := range groups[:min(top, len(groups))] {
		kept[group] = true
	}
	folded := make(map[trafficBucket]map[float64]float64, len(buckets))
	for key, counts := range buckets {
		if !kept[key.group] {
			if histogram {
				continue
			}
			key.group, key.rest = groupKey{}, true
		}
		if folded[key] == nil {
			folded[key] = map[float64]float64{}
		}
		for bound, count := range counts {
			folded[key][bound] += count
		}
	}
	return folded
}

// plausibleStart precedes every real accumulation start.
var plausibleStart = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

func addTrafficSample(
	buckets map[trafficBucket]map[float64]float64,
	sample, previous trafficSample,
	req *observabilityv1.QueryMetricsRequest,
	histogram bool,
) {
	start, end := req.GetStartTime().AsTime(), req.GetEndTime().AsTime()
	if sample.end.Before(start) || !sample.end.After(sample.start) {
		return
	}
	values := slices.Clone(sample.values)
	from := sample.start
	switch sample.temporality {
	case 1:
		// Envoy's OTLP sink starts its first delta at its creation time, counted in microseconds.
		if from.Before(plausibleStart) {
			from = time.UnixMicro(from.UnixNano())
		}
	case 2:
		// The interval since the previous sample spans resets; the first sample has no interval.
		if previous.stream != sample.stream || !sample.end.After(previous.end) {
			return
		}
		if previous.start.Equal(sample.start) && slices.Equal(previous.bounds, sample.bounds) {
			reset := len(values) != len(previous.values)
			if !reset {
				for i, v := range values {
					if v < previous.values[i] {
						reset = true
						break
					}
				}
			}
			if !reset {
				for i := range values {
					values[i] -= previous.values[i]
				}
			}
		}
		from = previous.end
	default:
		return
	}
	if histogram && len(values) != len(sample.bounds)+1 {
		return
	}
	duration := sample.end.Sub(from).Seconds()
	if duration <= 0 {
		return
	}
	clippedFrom, clippedEnd := from, sample.end
	if clippedFrom.Before(start) {
		clippedFrom = start
	}
	if clippedEnd.After(end) {
		clippedEnd = end
	}
	interval := time.Duration(req.GetIntervalSeconds()) * time.Second
	origin := time.Unix(0, 0)
	first := origin.Add(clippedFrom.Sub(origin).Truncate(interval))
	if first.After(clippedFrom) {
		first = first.Add(-interval)
	}
	for at := first; at.Before(clippedEnd); at = at.Add(interval) {
		left, right := at, at.Add(interval)
		if left.Before(clippedFrom) {
			left = clippedFrom
		}
		if right.After(clippedEnd) {
			right = clippedEnd
		}
		weight := right.Sub(left).Seconds() / duration
		key := trafficBucket{
			resource: sample.resource,
			group:    newGroupKey(sample.group),
			region:   sample.region,
			time:     at,
		}
		counts := buckets[key]
		if counts == nil {
			counts = make(map[float64]float64)
			buckets[key] = counts
		}
		if histogram {
			addHistogramCounts(counts, sample.bounds, values, weight)
		} else {
			counts[math.Inf(1)] += values[0] * weight
		}
	}
}

func trafficSeries(
	buckets map[trafficBucket]map[float64]float64,
	req *observabilityv1.QueryMetricsRequest,
	histogram bool,
) []*observabilityv1.MetricSeries {
	keys := make([]trafficBucket, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b trafficBucket) int {
		if n := strings.Compare(a.resource, b.resource); n != 0 {
			return n
		}
		if n := slices.Compare(a.group[:], b.group[:]); n != 0 {
			return n
		}
		if a.rest != b.rest {
			if a.rest {
				return 1
			}
			return -1
		}
		if n := strings.Compare(a.region, b.region); n != 0 {
			return n
		}
		return a.time.Compare(b.time)
	})
	var result []*observabilityv1.MetricSeries
	var current trafficBucket
	for _, key := range keys {
		value := buckets[key][math.Inf(1)]
		if histogram {
			quantile := map[string]float64{"p50": .5, "p95": .95, "p99": .99}[req.GetAggregation()]
			value = histogramQuantile(buckets[key], quantile)
			if math.IsNaN(value) {
				continue
			}
		} else {
			from, to := key.time, key.time.Add(time.Duration(req.GetIntervalSeconds())*time.Second)
			if start := req.GetStartTime().AsTime(); from.Before(start) {
				from = start
			}
			if end := req.GetEndTime().AsTime(); to.After(end) {
				to = end
			}
			value /= to.Sub(from).Seconds()
		}
		identity := trafficBucket{resource: key.resource, group: key.group, region: key.region, rest: key.rest}
		if len(result) == 0 || identity != current {
			current = identity
			series := &observabilityv1.MetricSeries{ResourceId: key.resource, Rest: key.rest}
			labelGroup(series, req, key.group[:], key.rest)
			labelRegion(series, req, key.region)
			result = append(result, series)
		}
		series := result[len(result)-1]
		series.Points = append(
			series.Points,
			&observabilityv1.MetricPoint{Timestamp: timestamppb.New(key.time), Value: value},
		)
	}
	return result
}

func addHistogramCounts(counts map[float64]float64, bounds, values []float64, weight float64) {
	common := append(slices.Clone(bounds), math.Inf(1))
	if len(counts) > 0 {
		// Only shared boundaries preserve whole buckets when replicas use different layouts.
		common = slices.DeleteFunc(common, func(bound float64) bool { _, ok := counts[bound]; return !ok })
		for bound, count := range counts {
			index := sort.SearchFloat64s(common, bound)
			if common[index] != bound {
				counts[common[index]] += count
				delete(counts, bound)
			}
		}
	}
	for i, value := range values {
		upper := math.Inf(1)
		if i < len(bounds) {
			upper = bounds[i]
		}
		counts[common[sort.SearchFloat64s(common, upper)]] += value * weight
	}
}

func histogramQuantile(counts map[float64]float64, quantile float64) float64 {
	bounds := make([]float64, 0, len(counts))
	total := 0.0
	for bound, count := range counts {
		bounds = append(bounds, bound)
		total += count
	}
	if total == 0 || len(bounds) < 2 {
		return math.NaN()
	}
	slices.Sort(bounds)
	rank, cumulative, lower := total*quantile, 0.0, 0.0
	for _, upper := range bounds {
		count := counts[upper]
		if cumulative+count >= rank {
			if math.IsInf(upper, 1) {
				return lower
			}
			if upper <= 0 {
				lower = upper
			}
			return lower + (upper-lower)*(rank-cumulative)/count
		}
		cumulative += count
		lower = upper
	}
	return math.NaN()
}
