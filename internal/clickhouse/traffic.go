package clickhouse

import (
	"context"
	"fmt"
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
	histogramCounts = trafficSource{table: histogramTables, values: "[toFloat64(Count)]", bounds: noBounds}
	// histogramBuckets take percentiles of a histogram's observations.
	histogramBuckets = trafficSource{
		table:     histogramTables,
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

// trafficQuery rates or interpolates each series' buckets; percentiles read buckets only for the top groups.
func trafficQuery(
	req *observabilityv1.QueryMetricsRequest,
	source trafficSource,
	timeout time.Duration,
) (string, []any) {
	b := &positionalBinder{}
	filters := metricsFilters(req, b)
	filters = append(filters, "MetricName = "+b.str(req.GetMetricName()),
		fmt.Sprintf("bitAnd(Flags, %d) = 0", noRecordedValueFlag))
	where := strings.Join(filters, " AND ")
	var stages []string
	top := req.GetTopGroups()
	kept := "true"
	if source.histogram && top > 0 {
		// Groups rank by observations over the range; histograms outside the top fold into no rest series.
		stages = trafficStages("observed", req, histogramCounts, where, kept)
		kept = fmt.Sprintf(
			"SeriesGroup IN (SELECT SeriesGroup FROM observed_totals GROUP BY SeriesGroup "+
				"ORDER BY sum(Total) DESC, SeriesGroup LIMIT %d)", top)
	}
	stages = append(stages, trafficStages("traffic", req, source, where, kept)...)
	start, end := req.GetStartTime().AsTime().UnixNano(), req.GetEndTime().AsTime().UnixNano()
	var query string
	if source.histogram {
		// Native zero counts are a point mass; finite explicit buckets ending at zero still interpolate.
		query = fmt.Sprintf(`SELECT Resource, SeriesGroup, false, Region, fromUnixTimestamp64Nano(Bucket),
 multiIf(isInfinite(Upper), Lower, PointMass > 0 AND Target > Cumulative[At] - PointMass, 0,
  At = 1 AND Upper <= 0, Upper, Lower + (Upper - Lower) * (Target - Below) / BucketMass)
 FROM (SELECT *, Total > 0 AND notEmpty(Common) AS Estimable,
  arrayPushBack(arraySort(Common), inf) AS Uppers,
  arrayMap(u -> arraySum(arrayMap((b, n) -> if(b <= u, n, 0), Observed.1, Observed.2)), Uppers) AS Cumulative,
  Cumulative[-1] * %g AS Target, arrayFirstIndex(c -> c >= Target, Cumulative) AS At,
  Uppers[At] AS Upper, if(At = 1, 0, Uppers[At - 1]) AS Lower, if(At = 1, 0, Cumulative[At - 1]) AS Below,
  if(Upper = 0, ZeroMass, 0) AS PointMass, Cumulative[At] - Below - PointMass AS BucketMass
  FROM traffic_totals WHERE Estimable)
 ORDER BY Resource, SeriesGroup, Region, Bucket`,
			map[string]float64{"p50": .5, "p95": .95, "p99": .99}[req.GetAggregation()])
	} else {
		ranked := "SELECT *, true AS Kept FROM traffic_totals"
		if top > 0 {
			// The window ranks the groups over one row per group and bucket.
			ranked = fmt.Sprintf(`SELECT *, dense_rank() OVER (ORDER BY GroupTotal DESC, SeriesGroup) <= %d AS Kept
 FROM (SELECT *, sum(Total) OVER (PARTITION BY SeriesGroup) AS GroupTotal FROM traffic_totals)`, top)
		}
		query = fmt.Sprintf(`SELECT Resource, if(Kept, SeriesGroup, CAST([], 'Array(String)')) AS Grp, NOT Kept AS Rest,
 Region, fromUnixTimestamp64Nano(Bucket),
 sum(Total) / ((least(Bucket + %[2]s, %[4]d) - greatest(Bucket, %[3]d)) / 1e9)
 FROM (%[1]s)
 GROUP BY Resource, Grp, Rest, Region, Bucket ORDER BY Resource, Grp, Rest, Region, Bucket`,
			ranked, bucketWidth(req), start, end)
	}
	query = "WITH " + strings.Join(stages, ",\n") + "\n" + query +
		fmt.Sprintf(" SETTINGS max_execution_time = %d", int(timeout.Seconds()))
	// Every stage list binds where twice.
	args := make([]any, 0, len(stages)/2*len(b.args))
	for range len(stages) / 2 {
		args = append(args, b.args...)
	}
	return query, args
}

func bucketWidth(req *observabilityv1.QueryMetricsRequest) string {
	return fmt.Sprintf("toInt64(%d)", int64(req.GetIntervalSeconds())*int64(time.Second))
}

// trafficStages are the four named stages that sum each kept series' increments per bucket into <name>_totals.
func trafficStages(
	name string,
	req *observabilityv1.QueryMetricsRequest,
	source trafficSource,
	where, kept string,
) []string {
	if source.filter != "" {
		where += " AND " + source.filter
	}
	start, end := req.GetStartTime().AsTime().UnixNano(), req.GetEndTime().AsTime().UnixNano()
	interval := bucketWidth(req)
	resource := resourceColumn
	if req.GetCombineResources() {
		resource = "''"
	}
	nativeIdentity, nativeColumns := "", ""
	nativeTag := ""
	if source.table == histogramTables {
		nativeIdentity = ", Native"
		if source.histogram {
			nativeTag = ", Native"
			nativeColumns = ", Native, Scale, ZeroCount, PositiveOffset, PositiveBucketCounts," +
				" NegativeOffset, NegativeBucketCounts"
		}
	}
	columns := fmt.Sprintf(
		"%[1]s AS Resource, %[2]s AS SeriesGroup, %[3]s AS Region, "+
			"sipHash128(mapSort(ResourceAttributes), ScopeName, ScopeVersion, "+
			"mapSort(ScopeAttributes), mapSort(Attributes), AggregationTemporality%[6]s) AS Stream, "+
			"toUnixTimestamp64Nano(StartTimeUnix) AS SampleStart, toUnixTimestamp64Nano(TimeUnix) AS SampleEnd, "+
			"AggregationTemporality AS Temporality, %[4]s AS Counts, %[5]s AS Bounds",
		resource, groupColumn(req), metricRegionColumn(req), source.values, source.bounds, nativeIdentity,
	)
	columns += nativeColumns
	// A cumulative stream's first sample in range counts from its latest sample one collection interval before.
	samples := fmt.Sprintf(`%[6]s_samples AS (SELECT * FROM (SELECT %[1]s FROM %[2]s WHERE %[3]s
 AND TimeUnix >= fromUnixTimestamp64Nano(%[4]d) AND TimeUnix <= fromUnixTimestamp64Nano(%[5]d)
 UNION ALL
 SELECT * FROM (SELECT %[1]s FROM %[2]s WHERE %[3]s AND AggregationTemporality = 2
 AND TimeUnix >= fromUnixTimestamp64Nano(%[7]d) AND TimeUnix < fromUnixTimestamp64Nano(%[4]d)
 ORDER BY TimeUnix DESC LIMIT 1 BY Stream)) WHERE %[8]s)`,
		columns, source.table, where, start, end, name, start-limitLookback.Nanoseconds(), kept)
	if source.table == histogramTables && source.histogram {
		_, body, _ := strings.Cut(samples, " AS ")
		samples = nativeHistogramSamples(name, body)
	}
	// Envoy's first delta starts at its creation in microseconds; a cumulative resets on a lower count or a new start.
	increments := fmt.Sprintf(`%[1]s_increments AS (SELECT Resource, SeriesGroup, Region, SampleEnd, Bounds%[4]s,
 arrayResize(PreviousCounts, length(Counts)) AS Previous,
 Temporality = 2 AND PreviousStart = SampleStart AND PreviousBounds = Bounds
  AND NOT arrayExists((n, p) -> n < p, Counts, Previous) AS Continues,
 if(Continues, arrayMap((n, p) -> n - p, Counts, Previous), Counts) AS Increments,
 if(Temporality = 1,
  if(SampleStart < %[2]d, toInt64(least(SampleStart * toInt128(1000), SampleEnd)), SampleStart),
  PreviousEnd) AS IntervalStart,
 SampleEnd >= %[3]d AND SampleEnd > SampleStart AND length(Counts) = length(Bounds) + 1 AS Valid,
 Temporality = 1 OR (Temporality = 2 AND HasPrevious) AS HasInterval
 FROM (SELECT *, row_number() OVER w > 1 AS HasPrevious,
  lagInFrame(SampleStart) OVER w AS PreviousStart, lagInFrame(SampleEnd) OVER w AS PreviousEnd,
  lagInFrame(Counts) OVER w AS PreviousCounts, lagInFrame(Bounds) OVER w AS PreviousBounds
  FROM %[1]s_samples WINDOW w AS (PARTITION BY Stream ORDER BY SampleEnd ROWS BETWEEN 1 PRECEDING AND CURRENT ROW))
 WHERE Valid AND HasInterval AND SampleEnd > IntervalStart)`,
		name, plausibleStart.UnixNano(), start, nativeTag)
	// Buckets align to the Unix epoch.
	buckets := fmt.Sprintf(`%[1]s_buckets AS (SELECT Resource, SeriesGroup, Region, Bucket, Bounds%[5]s,
 arrayMap(n -> n * (least(Bucket + %[2]s, ClippedEnd) - greatest(Bucket, ClippedStart))
  / (SampleEnd - IntervalStart), Increments) AS Counts
 FROM (SELECT *, greatest(IntervalStart, %[3]d) AS ClippedStart, least(SampleEnd, %[4]d) AS ClippedEnd
  FROM %[1]s_increments)
 ARRAY JOIN range(intDiv(ClippedStart, %[2]s) * %[2]s, ClippedEnd, %[2]s) AS Bucket)`,
		name, interval, start, end, nativeTag)
	histogram := ""
	if source.histogram {
		// Only boundaries every layout shares keep whole buckets when pods use different layouts.
		histogram = ", groupArrayIntersect(Bounds) AS Common, sumMap(arrayPushBack(Bounds, inf), Counts) AS Observed," +
			" sumIf(Counts[indexOf(Bounds, 0)], Native) AS ZeroMass"
	}
	totals := fmt.Sprintf(
		"%[1]s_totals AS (SELECT Resource, SeriesGroup, Region, Bucket, sum(arraySum(Counts)) AS Total%[2]s "+
			"FROM %[1]s_buckets GROUP BY Resource, SeriesGroup, Region, Bucket)",
		name, histogram)
	return []string{samples, increments, buckets, totals}
}
