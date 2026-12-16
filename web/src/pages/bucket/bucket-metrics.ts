import type { MetricSeries, RequestMetricBucket } from "@gen/loco/observability/v1/observability_pb";

import { ttfbMillis } from "@/lib/bucket";
import { DAY_MS, maybeTsMs } from "@/lib/time";
import { HOUR_MS, MINUTE_MS } from "@/lib/obs-time";

/** The time ranges of the usage charts: how far back each reaches and how wide each bar or point is. */
export const USAGE_RANGES = [
	{ value: "24h", spanMs: DAY_MS, stepMs: 30 * MINUTE_MS },
	{ value: "7d", spanMs: 7 * DAY_MS, stepMs: 2 * HOUR_MS },
	{ value: "30d", spanMs: 30 * DAY_MS, stepMs: 12 * HOUR_MS },
] as const;

export type UsageRange = (typeof USAGE_RANGES)[number]["value"];

export const USAGE_RANGE_VALUES = USAGE_RANGES.map((range) => range.value);

/** The span and bounds of a time window in milliseconds. */
export interface UsageWindow {
	startMs: number;
	endMs: number;
}

/** One step of the range: requests by outcome, first byte times, bytes moved and what the bucket stored. */
export interface UsageRow {
	time: number;
	ok: number;
	clientErrors: number;
	serverErrors: number;
	p50: number | undefined;
	p95: number | undefined;
	bytesOut: number;
	bytesIn: number;
	sizeBytes: number | undefined;
	objects: number | undefined;
}

function snap(time: number, stepMs: number): number {
	return Math.floor(time / stepMs) * stepMs;
}

/** The highest value of the series in each step. */
function maxByStep(series: readonly MetricSeries[] | undefined, stepMs: number): Map<number, number> {
	const steps = new Map<number, number>();
	for (const s of series ?? []) {
		for (const point of s.points) {
			const time = maybeTsMs(point.timestamp);
			if (time === undefined) continue;
			const key = snap(time, stepMs);
			steps.set(key, Math.max(steps.get(key) ?? point.value, point.value));
		}
	}
	return steps;
}

interface TrafficStep {
	requests: number;
	clientErrors: number;
	serverErrors: number;
	p50: number | undefined;
	p95: number | undefined;
	bytesOut: number;
	bytesIn: number;
}

const higher = (a: number | undefined, b: number | undefined) =>
	a === undefined || b === undefined ? (a ?? b) : Math.max(a, b);

/** The request buckets by step: counts and bytes added up and the slowest time to first byte where regions share a step. */
function byTraffic(buckets: readonly RequestMetricBucket[], stepMs: number): Map<number, TrafficStep> {
	const steps = new Map<number, TrafficStep>();
	for (const bucket of buckets) {
		const time = maybeTsMs(bucket.timestamp);
		if (time === undefined) continue;
		const key = snap(time, stepMs);
		const have = steps.get(key);
		steps.set(key, {
			requests: (have?.requests ?? 0) + Number(bucket.requests),
			clientErrors: (have?.clientErrors ?? 0) + Number(bucket.clientErrors),
			serverErrors: (have?.serverErrors ?? 0) + Number(bucket.serverErrors),
			p50: higher(have?.p50, ttfbMillis(bucket.ttfbP50Millis)),
			p95: higher(have?.p95, ttfbMillis(bucket.ttfbP95Millis)),
			bytesOut: (have?.bytesOut ?? 0) + Number(bucket.bytesOut),
			bytesIn: (have?.bytesIn ?? 0) + Number(bucket.bytesIn),
		});
	}
	return steps;
}

/** The request buckets and usage gauges as one row per step that starts inside the window, so a range holds its whole number of bars; counts and bytes are zero where nothing was served, and first byte times and gauges are missing. */
export function usageRows(
	traffic: readonly RequestMetricBucket[] | undefined,
	size: readonly MetricSeries[] | undefined,
	objects: readonly MetricSeries[] | undefined,
	stepMs: number,
	window: UsageWindow,
): UsageRow[] {
	const requests = byTraffic(traffic ?? [], stepMs);
	const sizes = maxByStep(size, stepMs);
	const counts = maxByStep(objects, stepMs);
	const rows: UsageRow[] = [];
	for (let time = Math.ceil(window.startMs / stepMs) * stepMs; time < window.endMs; time += stepMs) {
		const step = requests.get(time);
		const clientErrors = step?.clientErrors ?? 0;
		const serverErrors = step?.serverErrors ?? 0;
		rows.push({
			time,
			ok: Math.max(0, (step?.requests ?? 0) - clientErrors - serverErrors),
			clientErrors,
			serverErrors,
			p50: step?.p50,
			p95: step?.p95,
			bytesOut: step?.bytesOut ?? 0,
			bytesIn: step?.bytesIn ?? 0,
			sizeBytes: sizes.get(time),
			objects: counts.get(time),
		});
	}
	return rows;
}

/** Whether any step served a request, moved a byte, measured a first byte time or has a stored size. */
export function hasUsage(rows: readonly UsageRow[]): boolean {
	return rows.some(
		(row) =>
			row.ok + row.clientErrors + row.serverErrors + row.bytesOut + row.bytesIn > 0 ||
			row.p50 !== undefined ||
			row.p95 !== undefined ||
			row.sizeBytes !== undefined ||
			row.objects !== undefined,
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
