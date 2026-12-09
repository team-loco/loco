import type { MetricSeries, RequestMetricBucket } from "@gen/loco/observability/v1/observability_pb";

import {
	BUCKET_METRICS,
	OUTCOME_ATTRIBUTE,
	OUTCOME_CLIENT_ERROR,
	OUTCOME_SERVER_ERROR,
	ttfbMillis,
} from "@/lib/bucket";
import { DAY_MS, maybeTsMs } from "@/lib/time";
import { HOUR_MS, MINUTE_MS } from "@/lib/obs-time";
import { type TrafficWindow, trafficBucketTotal } from "@/lib/traffic";

/** The time ranges of the usage charts: how far back each reaches and how wide each bar or point is. */
export const USAGE_RANGES = [
	{ value: "24h", spanMs: DAY_MS, stepMs: 30 * MINUTE_MS },
	{ value: "7d", spanMs: 7 * DAY_MS, stepMs: 2 * HOUR_MS },
	{ value: "30d", spanMs: 30 * DAY_MS, stepMs: 12 * HOUR_MS },
] as const;

export type UsageRange = (typeof USAGE_RANGES)[number]["value"];

export const USAGE_RANGE_VALUES = USAGE_RANGES.map((range) => range.value);

/** The request counts of a bucket's usage charts: a rate per second, split by outcome. */
export const USAGE_REQUESTS_QUERY = {
	metricName: BUCKET_METRICS.requests,
	aggregation: "rate",
	groupByAttribute: OUTCOME_ATTRIBUTE,
} as const;

/** One step of the range: requests by outcome, latency percentiles and bytes moved. */
export interface UsageRow {
	time: number;
	ok: number;
	clientErrors: number;
	serverErrors: number;
	p50: number | undefined;
	p95: number | undefined;
	bytesOut: number;
	bytesIn: number;
}

function snap(time: number, stepMs: number): number {
	return Math.floor(time / stepMs) * stepMs;
}

/** The values of the series by step, summed where several land in one step, or the highest. */
function byStep(
	series: readonly MetricSeries[] | undefined,
	stepMs: number,
	combine: "sum" | "max",
): Map<number, number> {
	const steps = new Map<number, number>();
	for (const s of series ?? []) {
		for (const point of s.points) {
			const time = maybeTsMs(point.timestamp);
			if (time === undefined) continue;
			const key = snap(time, stepMs);
			const have = steps.get(key);
			steps.set(
				key,
				have === undefined ? point.value : combine === "sum" ? have + point.value : Math.max(have, point.value),
			);
		}
	}
	return steps;
}

/** The request rates by outcome and the gateway's buckets as one row per step that starts inside the window, so a range holds its whole number of bars; counts and bytes are zero where nothing was served and latency is missing. */
export function usageRows(
	requests: readonly MetricSeries[] | undefined,
	traffic: readonly RequestMetricBucket[] | undefined,
	stepMs: number,
	window: TrafficWindow,
): UsageRow[] {
	const rate = (outcome: string | undefined) =>
		byStep(
			(requests ?? []).filter((s) => outcome === undefined || s.labels[OUTCOME_ATTRIBUTE] === outcome),
			stepMs,
			"sum",
		);
	const [all, clientErrors, serverErrors] = [rate(undefined), rate(OUTCOME_CLIENT_ERROR), rate(OUTCOME_SERVER_ERROR)];
	const gateway = byGateway(traffic ?? [], stepMs);
	const total = (rates: Map<number, number>, time: number) =>
		trafficBucketTotal(rates.get(time) ?? 0, time, stepMs, window);
	const rows: UsageRow[] = [];
	for (let time = Math.ceil(window.startMs / stepMs) * stepMs; time < window.endMs; time += stepMs) {
		const failed4 = total(clientErrors, time);
		const failed5 = total(serverErrors, time);
		const step = gateway.get(time);
		rows.push({
			time,
			ok: Math.max(0, total(all, time) - failed4 - failed5),
			clientErrors: failed4,
			serverErrors: failed5,
			p50: step?.p50,
			p95: step?.p95,
			bytesOut: step?.bytesOut ?? 0,
			bytesIn: step?.bytesIn ?? 0,
		});
	}
	return rows;
}

interface GatewayStep {
	p50: number | undefined;
	p95: number | undefined;
	bytesOut: number;
	bytesIn: number;
}

const higher = (a: number | undefined, b: number | undefined) =>
	a === undefined || b === undefined ? (a ?? b) : Math.max(a, b);

/** The gateway buckets by step: bytes added up and the slowest time to first byte where regions share a step. */
function byGateway(buckets: readonly RequestMetricBucket[], stepMs: number): Map<number, GatewayStep> {
	const steps = new Map<number, GatewayStep>();
	for (const bucket of buckets) {
		const time = maybeTsMs(bucket.timestamp);
		if (time === undefined) continue;
		const key = snap(time, stepMs);
		const have = steps.get(key);
		steps.set(key, {
			p50: higher(have?.p50, ttfbMillis(bucket.ttfbP50Millis)),
			p95: higher(have?.p95, ttfbMillis(bucket.ttfbP95Millis)),
			bytesOut: (have?.bytesOut ?? 0) + Number(bucket.bytesOut),
			bytesIn: (have?.bytesIn ?? 0) + Number(bucket.bytesIn),
		});
	}
	return steps;
}

/** Whether any step served a request, moved a byte or measured a latency. */
export function hasTraffic(rows: readonly UsageRow[]): boolean {
	return rows.some(
		(row) =>
			row.ok + row.clientErrors + row.serverErrors + row.bytesOut + row.bytesIn > 0 ||
			row.p50 !== undefined ||
			row.p95 !== undefined,
	);
}

/** The indexes of `count` labels spread from the first row to the last. */
export function axisIndexes(rows: number, count = 4): number[] {
	if (rows <= count) return Array.from({ length: rows }, (_, i) => i);
	return Array.from({ length: count }, (_, i) => Math.round((i * (rows - 1)) / (count - 1)));
}

const TOP_STEPS = [2, 4, 6, 8, 10];

/** A top and three ticks (zero, half, top) that cover `peak` with round numbers. */
export function chartScale(peak: number): { top: number; ticks: number[] } {
	if (peak <= 0) return { top: 2, ticks: [0, 1, 2] };
	const magnitude = 10 ** Math.floor(Math.log10(peak));
	const top = (TOP_STEPS.find((step) => step * magnitude >= peak) ?? 10) * magnitude;
	return { top, ticks: [0, top / 2, top] };
}

/** A latency in milliseconds, in seconds from one second up. */
export function formatLatency(ms: number): string {
	if (ms >= 1000) return `${(ms / 1000).toFixed(ms >= 10_000 ? 0 : 1)}s`;
	return `${ms >= 10 || ms === 0 ? Math.round(ms).toString() : ms.toFixed(1)}ms`;
}
