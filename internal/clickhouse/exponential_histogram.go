package clickhouse

import "fmt"

// Both OTLP histogram encodings feed the same rate and percentile calculations.
// Native bucket layouts are aligned across contributing streams before subtracting samples.
const histogramTables = `(SELECT
 ResourceAttributes, ScopeName, ScopeVersion, ScopeAttributes, ServiceName, MetricName, Attributes,
 StartTimeUnix, TimeUnix, Count, AggregationTemporality, Flags, WorkspaceId, ResourceId, EnvironmentId,
 ClusterId, PodName, NodeName, BucketCounts, ExplicitBounds,
 false AS Native, toInt32(0) AS Scale, toUInt64(0) AS ZeroCount,
 toInt32(0) AS PositiveOffset, CAST([], 'Array(UInt64)') AS PositiveBucketCounts,
 toInt32(0) AS NegativeOffset, CAST([], 'Array(UInt64)') AS NegativeBucketCounts
 FROM otel_metrics_histogram
 UNION ALL SELECT
 ResourceAttributes, ScopeName, ScopeVersion, ScopeAttributes, ServiceName, MetricName, Attributes,
 StartTimeUnix, TimeUnix, Count, AggregationTemporality, Flags, WorkspaceId, ResourceId, EnvironmentId,
 ClusterId, PodName, NodeName, CAST([], 'Array(UInt64)'), CAST([], 'Array(Float64)'),
 true AS Native, Scale, ZeroCount, PositiveOffset, PositiveBucketCounts, NegativeOffset, NegativeBucketCounts
 FROM otel_metrics_exponential_histogram)`

// nativeHistogramSamples normalizes only the samples already selected by the request,
// including its cumulative baseline. A shared scale and extent keep a growing or
// downscaled native histogram from looking like a reset. Empty buckets remain zero.
func nativeHistogramSamples(name, samples string) string {
	bucketCounts := func(side string) string {
		return fmt.Sprintf(`arrayMap(i -> arraySum(arrayMap((n,j) ->
 if(toInt64(floor((%[1]sOffset + toInt64(j) - 1) * exp2(CommonScale - Scale))) = i, n, toUInt64(0)),
 %[1]sBucketCounts, arrayEnumerate(%[1]sBucketCounts))), %[1]sIndices)`, side)
	}
	return fmt.Sprintf(`%[1]s_raw AS %[2]s,
%[1]s_samples AS (SELECT * EXCEPT(Counts, Bounds),
 if(Native, arrayMap(n -> toFloat64(n),
 arrayConcat([toUInt64(0)], arrayReverse(%[3]s),
 [ZeroCount, toUInt64(0)], %[4]s, [toUInt64(0)])), Counts) AS Counts,
 if(Native, arrayConcat([-exp2(NegativeEnd * exp2(-CommonScale))],
 arrayMap(i -> -exp2(i * exp2(-CommonScale)), arrayReverse(NegativeIndices)),
 [toFloat64(0), exp2(PositiveBegin * exp2(-CommonScale))],
 arrayMap(i -> exp2((i+1) * exp2(-CommonScale)), PositiveIndices)), Bounds) AS Bounds
 FROM (SELECT *, range(PositiveBegin, PositiveEnd) AS PositiveIndices,
 range(NegativeBegin, NegativeEnd) AS NegativeIndices
 FROM (SELECT *,
 toInt64(minIf(floor(PositiveOffset * exp2(CommonScale-Scale)),
 notEmpty(PositiveBucketCounts)) OVER w) AS PositiveBegin,
 toInt64(maxIf(ceil((PositiveOffset+length(PositiveBucketCounts)) * exp2(CommonScale-Scale)),
 notEmpty(PositiveBucketCounts)) OVER w) AS PositiveEnd,
 toInt64(minIf(floor(NegativeOffset * exp2(CommonScale-Scale)),
 notEmpty(NegativeBucketCounts)) OVER w) AS NegativeBegin,
 toInt64(maxIf(ceil((NegativeOffset+length(NegativeBucketCounts)) * exp2(CommonScale-Scale)),
 notEmpty(NegativeBucketCounts)) OVER w) AS NegativeEnd
 FROM (SELECT *, min(Scale) OVER (PARTITION BY Resource, SeriesGroup, Region, Native) AS CommonScale FROM %[1]s_raw)
 WINDOW w AS (PARTITION BY Resource, SeriesGroup, Region, Native))))`,
		name, samples, bucketCounts("Negative"), bucketCounts("Positive"))
}
