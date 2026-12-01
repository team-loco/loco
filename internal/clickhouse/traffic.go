package clickhouse

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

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
	query, args := trafficQuery(req, source, c.queryTimeout)
	rows, err := c.query(ctx, "QueryTrafficMetrics", query, args...)
	if err != nil {
		return nil, fmt.Errorf("query traffic metrics: %w", err)
	}
	defer rows.Close()
	type identity struct {
		resource, region string
		group            groupKey
		rest             bool
	}
	var (
		result  []*observabilityv1.MetricSeries
		current identity
	)
	for rows.Next() {
		var (
			key   identity
			group []string
			at    time.Time
			value float64
		)
		if err := rows.Scan(&key.resource, &group, &key.rest, &key.region, &at, &value); err != nil {
			return nil, fmt.Errorf("scan traffic metric: %w", err)
		}
		key.group = newGroupKey(group)
		if len(result) == 0 || key != current {
			current = key
			series := &observabilityv1.MetricSeries{ResourceId: key.resource, Rest: key.rest}
			labelGroup(series, req, group, key.rest)
			labelRegion(series, req, key.region)
			result = append(result, series)
		}
		series := result[len(result)-1]
		point := &observabilityv1.MetricPoint{Timestamp: timestamppb.New(at), Value: value}
		series.Points = append(series.Points, point)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate traffic metrics: %w", err)
	}
	return result, nil
}

// plausibleStart precedes every real accumulation start.
var plausibleStart = time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)

// trafficQuery spreads each sample's increment over the buckets its interval overlaps, then rates or interpolates them.
func trafficQuery(
	req *observabilityv1.QueryMetricsRequest,
	source trafficSource,
	timeout time.Duration,
) (string, []any) {
	b := &positionalBinder{}
	filters := metricsFilters(req, b)
	filters = append(filters, "MetricName = "+b.str(req.GetMetricName()),
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag))
	if source.filter != "" {
		filters = append(filters, source.filter)
	}
	where := strings.Join(filters, " AND ")
	start, end := req.GetStartTime().AsTime().UnixNano(), req.GetEndTime().AsTime().UnixNano()
	interval := fmt.Sprintf("toInt64(%d)", int64(req.GetIntervalSeconds())*int64(time.Second))
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	columns := fmt.Sprintf(
		"%s AS Resource, %s AS SeriesGroup, %s AS Region, "+
			"toJSONString(tuple(mapSort(ResourceAttributes), ScopeName, ScopeVersion, "+
			"mapSort(ScopeAttributes), mapSort(Attributes), AggregationTemporality)) AS Stream, "+
			"toUnixTimestamp64Nano(StartTimeUnix) AS SampleStart, toUnixTimestamp64Nano(TimeUnix) AS SampleEnd, "+
			"AggregationTemporality AS Temporality, %s AS Counts, %s AS Bounds",
		resource, groupColumn(req), metricRegionColumn(req), source.values, source.bounds,
	)
	// The latest sample before the range is the predecessor of the range's first.
	samples := fmt.Sprintf(`SELECT %[1]s FROM %[2]s WHERE %[3]s
 AND TimeUnix >= fromUnixTimestamp64Nano(%[4]d) AND TimeUnix <= fromUnixTimestamp64Nano(%[5]d)
 UNION ALL
 SELECT * FROM (SELECT %[1]s FROM %[2]s WHERE %[3]s AND TimeUnix < fromUnixTimestamp64Nano(%[4]d)
 ORDER BY TimeUnix DESC LIMIT 1 BY Stream)`,
		columns, source.table, where, start, end)
	// Envoy's first delta starts at its creation in microseconds; a cumulative resets on a lower count or a new start.
	increments := fmt.Sprintf(`SELECT Resource, SeriesGroup, Region, SampleEnd, Bounds,
 if(Temporality = 1,
  if(SampleStart < %[2]d, toInt64(least(SampleStart * toInt128(1000), SampleEnd)), SampleStart),
  PreviousEnd) AS IntervalStart,
 if(Temporality = 2 AND PreviousStart = SampleStart AND PreviousBounds = Bounds
  AND length(PreviousCounts) = length(Counts)
  AND NOT arrayExists((n, p) -> n < p, Counts, arrayResize(PreviousCounts, length(Counts))),
  arrayMap((n, p) -> n - p, Counts, arrayResize(PreviousCounts, length(Counts))), Counts) AS Increments
 FROM (SELECT *, row_number() OVER w > 1 AS HasPrevious,
  lagInFrame(SampleStart) OVER w AS PreviousStart, lagInFrame(SampleEnd) OVER w AS PreviousEnd,
  lagInFrame(Counts) OVER w AS PreviousCounts, lagInFrame(Bounds) OVER w AS PreviousBounds
  FROM (%[1]s) WINDOW w AS (PARTITION BY Stream ORDER BY SampleEnd ROWS BETWEEN 1 PRECEDING AND CURRENT ROW))
 WHERE SampleEnd >= %[3]d AND SampleEnd > SampleStart
  AND (Temporality = 1 OR (Temporality = 2 AND HasPrevious AND SampleEnd > PreviousEnd))
  AND length(Counts) = length(Bounds) + 1`,
		samples, plausibleStart.UnixNano(), start)
	// Buckets align to the Unix epoch.
	buckets := fmt.Sprintf(`SELECT Resource, SeriesGroup, Region, Bucket, Bounds,
 arrayMap(n -> n * (least(Bucket + %[2]s, ClippedEnd) - greatest(Bucket, ClippedStart))
  / (SampleEnd - IntervalStart), Increments) AS Counts
 FROM (SELECT *, greatest(IntervalStart, %[3]d) AS ClippedStart, least(SampleEnd, %[4]d) AS ClippedEnd
  FROM (%[1]s) WHERE SampleEnd > IntervalStart)
 ARRAY JOIN range(intDiv(ClippedStart, %[2]s) * %[2]s, ClippedEnd, %[2]s) AS Bucket`,
		increments, interval, start, end)
	histogram := ""
	if source.histogram {
		// Only boundaries every layout shares keep whole buckets when pods use different layouts.
		histogram = ", groupArrayIntersect(Bounds) AS Common, sumMap(arrayPushBack(Bounds, inf), Counts) AS Observed"
	}
	totals := fmt.Sprintf(
		"SELECT Resource, SeriesGroup, Region, Bucket, sum(arraySum(Counts)) AS Total%s FROM (%s) "+
			"GROUP BY Resource, SeriesGroup, Region, Bucket",
		histogram, buckets)
	ranked := "SELECT *, true AS Kept FROM (" + totals + ")"
	if top := req.GetTopGroups(); top > 0 {
		// Groups rank by their counts over the range; ties go to the first group in order.
		ranked = fmt.Sprintf(`SELECT *, dense_rank() OVER (ORDER BY GroupTotal DESC, SeriesGroup) <= %d AS Kept
 FROM (SELECT *, sum(Total) OVER (PARTITION BY SeriesGroup) AS GroupTotal FROM (%s))`, top, totals)
	}
	var query string
	if source.histogram {
		quantile := map[string]float64{"p50": .5, "p95": .95, "p99": .99}[req.GetAggregation()]
		// Histograms outside the top groups do not fold into a rest series.
		query = fmt.Sprintf(`SELECT Resource, SeriesGroup, false, Region, fromUnixTimestamp64Nano(Bucket),
 multiIf(isInfinite(Upper), Lower, Upper <= 0, Upper,
  Lower + (Upper - Lower) * (Target - Below) / (Cumulative[At] - Below))
 FROM (SELECT *, arrayPushBack(arraySort(Common), inf) AS Uppers,
  arrayMap(u -> arraySum(arrayMap((b, n) -> if(b <= u, n, 0), Observed.1, Observed.2)), Uppers) AS Cumulative,
  Cumulative[-1] * %[2]g AS Target, arrayFirstIndex(c -> c >= Target, Cumulative) AS At,
  Uppers[At] AS Upper, if(At = 1, 0, Uppers[At - 1]) AS Lower, if(At = 1, 0, Cumulative[At - 1]) AS Below
  FROM (%[1]s) WHERE Kept AND Total > 0 AND notEmpty(Common))
 ORDER BY Resource, SeriesGroup, Region, Bucket`,
			ranked, quantile)
	} else {
		query = fmt.Sprintf(`SELECT Resource, if(Kept, SeriesGroup, CAST([], 'Array(String)')) AS Grp, NOT Kept AS Rest,
 Region, fromUnixTimestamp64Nano(Bucket),
 sum(Total) / ((least(Bucket + %[2]s, %[4]d) - greatest(Bucket, %[3]d)) / 1e9)
 FROM (%[1]s) GROUP BY Resource, Grp, Rest, Region, Bucket ORDER BY Resource, Grp, Rest, Region, Bucket`,
			ranked, interval, start, end)
	}
	query += fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	// The filters appear twice: once for the range, once for each stream's predecessor.
	return query, slices.Concat(b.args, b.args)
}
