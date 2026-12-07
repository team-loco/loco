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
// including its cumulative baseline. Shared edges at the coarsest input scale
// preserve cumulative subtraction without expanding the empty space between streams.
func nativeHistogramSamples(name, samples string) string {
	bucketCounts := func(side string) string {
		return fmt.Sprintf(`arrayMap(i -> arraySum(arrayMap((n,j) ->
 if(toInt64(floor((%[1]sOffset + toInt64(j) - 1) * exp2(CommonScale - Scale))) = i, n, toUInt64(0)),
 %[1]sBucketCounts, arrayEnumerate(%[1]sBucketCounts))), %[1]sIndices)`, side)
	}
	edges := func(side string) string {
		sign, comparison := "", ">"
		if side == "Negative" {
			sign, comparison = "-", "<"
		}
		// Explicit bounds on the common exponential grid can split empty gaps without
		// splitting a populated bucket. Retain them for mixed-encoding percentiles.
		return fmt.Sprintf(`arraySort(groupUniqArrayArray(arrayConcat(
 arrayMap(j -> toInt64(floor((%[1]sOffset + toInt64(j) - 1) * exp2(CommonScale-Scale))),
 arrayEnumerate(%[1]sBucketCounts)),
 arrayMap(j -> toInt64(floor((%[1]sOffset + toInt64(j) - 1) * exp2(CommonScale-Scale))) + 1,
 arrayEnumerate(%[1]sBucketCounts)),
 arrayFilter(i -> has(SharedExplicitBounds, %[2]sexp2(i * exp2(-CommonScale))),
 arrayMap(x -> toInt64(round(log2(abs(x)) * exp2(CommonScale))),
 arrayFilter(x -> isFinite(x) AND x %[3]s 0, SharedExplicitBounds))))) OVER w) AS %[1]sEdges`, side, sign, comparison)
	}

	return fmt.Sprintf(`%[1]s_raw AS %[2]s,
%[1]s_samples AS (SELECT * EXCEPT(Counts, Bounds),
 if(Native, arrayMap(n -> toFloat64(n),
 arrayConcat([toUInt64(0)], arrayReverse(%[3]s),
 [ZeroCount, toUInt64(0)], %[4]s, [toUInt64(0)])), Counts) AS Counts,
 if(Native, arrayConcat([-exp2(NegativeEnd * exp2(-CommonScale))],
 arrayMap(i -> -exp2(i * exp2(-CommonScale)), arrayReverse(NegativeIndices)),
 [toFloat64(0), exp2(PositiveBegin * exp2(-CommonScale))],
 arrayMap(i -> exp2(i * exp2(-CommonScale)), arrayPopFront(PositiveEdges))), Bounds) AS Bounds
 FROM (SELECT *, arrayPopBack(PositiveEdges) AS PositiveIndices,
 arrayPopBack(NegativeEdges) AS NegativeIndices,
 PositiveEdges[1] AS PositiveBegin, NegativeEdges[-1] AS NegativeEnd
 FROM (SELECT *, %[5]s, %[6]s
 FROM (SELECT *, min(Scale) OVER (PARTITION BY Resource, SeriesGroup, Region, Native) AS CommonScale,
 groupUniqArrayArray(if(Native, CAST([], 'Array(Float64)'), Bounds))
 OVER (PARTITION BY Resource, SeriesGroup, Region) AS SharedExplicitBounds FROM %[1]s_raw)
 WINDOW w AS (PARTITION BY Resource, SeriesGroup, Region, Native))))`,
		name, samples, bucketCounts("Negative"), bucketCounts("Positive"), edges("Negative"), edges("Positive"))
}
