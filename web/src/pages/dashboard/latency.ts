import { LatencyPercentile, type LatencyWidget } from "@gen/loco/user/v1/preferences_pb";

import { stepSeconds } from "@/lib/obs-time";
import { TRAFFIC_METRICS } from "@/lib/traffic";

import type { DashboardScope } from "./widgets";

/**
 * A bucket wider than the Unix time of any range's end: buckets align to the epoch, so the server
 * merges every observation of the range into one and takes its percentile.
 */
export const WHOLE_RANGE_SECONDS = 2 ** 31 - 1;

const PERCENTILES = {
	[LatencyPercentile.UNSPECIFIED]: "p95",
	[LatencyPercentile.P50]: "p50",
	[LatencyPercentile.P95]: "p95",
	[LatencyPercentile.P99]: "p99",
} as const;

/**
 * The reads of one latency tile: the percentile over the range and over the one before it, per bucket
 * for the sparkline, and per resource. The server merges histograms for each; none is averaged here.
 */
export function latencyRequests(
	settings: LatencyWidget,
	{ workspaceId, environmentId, nowMs }: DashboardScope,
	{ spanMs, retentionMs, resourceIds }: { spanMs: number; retentionMs: number | undefined; resourceIds: string[] },
) {
	const percentile = PERCENTILES[settings.percentile];
	const stepMs = stepSeconds(spanMs) * 1000;
	const series = {
		workspaceId,
		environmentId,
		resourceIds,
		spanMs,
		metricName: TRAFFIC_METRICS[3].metricName,
		aggregation: percentile,
		combineResources: true,
	};
	const total = { ...series, intervalSeconds: WHOLE_RANGE_SECONDS };
	return {
		percentile,
		stepMs,
		total,
		prior: { ...total, endMs: Math.floor(nowMs / stepMs) * stepMs - spanMs },
		series,
		perResource: { ...total, combineResources: false },
		// A range before this one that is only partly kept would compare a different window.
		comparable: retentionMs !== undefined && 2 * spanMs <= retentionMs,
	};
}
