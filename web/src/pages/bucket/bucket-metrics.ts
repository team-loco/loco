import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { BUCKET_METRICS } from "@/lib/bucket";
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

const CODE_CLASS = "envoy.response_code_class";

/** The metrics a bucket's usage charts read; rates are per second and become counts per bar. */
export const USAGE_QUERIES = [
	{ field: "requests", metricName: BUCKET_METRICS.requests, aggregation: "rate" },
	{
		field: "clientErrors",
		metricName: BUCKET_METRICS.requestsByClass,
		aggregation: "rate",
		attributes: { [CODE_CLASS]: "4" },
	},
	{
		field: "serverErrors",
		metricName: BUCKET_METRICS.requestsByClass,
		aggregation: "rate",
		attributes: { [CODE_CLASS]: "5" },
	},
	{ field: "p50", metricName: BUCKET_METRICS.latency, aggregation: "p50" },
	{ field: "p95", metricName: BUCKET_METRICS.latency, aggregation: "p95" },
	{ field: "bytesOut", metricName: BUCKET_METRICS.bytesOut, aggregation: "rate" },
	{ field: "bytesIn", metricName: BUCKET_METRICS.bytesIn, aggregation: "rate" },
] as const;

export type UsageField = (typeof USAGE_QUERIES)[number]["field"];

export type UsageSeries = Record<UsageField, readonly MetricSeries[] | undefined>;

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

/** One row per step that starts inside the window, so a range holds its whole number of bars; counts and bytes are zero where nothing was served and latency is missing. */
export function usageRows(series: UsageSeries, stepMs: number, window: TrafficWindow): UsageRow[] {
	const rate = (field: UsageField) => byStep(series[field], stepMs, "sum");
	const [requests, clientErrors, serverErrors, bytesOut, bytesIn] = [
		rate("requests"),
		rate("clientErrors"),
		rate("serverErrors"),
		rate("bytesOut"),
		rate("bytesIn"),
	];
	const p50 = byStep(series.p50, stepMs, "max");
	const p95 = byStep(series.p95, stepMs, "max");
	const total = (rates: Map<number, number>, time: number) =>
		trafficBucketTotal(rates.get(time) ?? 0, time, stepMs, window);
	const rows: UsageRow[] = [];
	for (let time = Math.ceil(window.startMs / stepMs) * stepMs; time < window.endMs; time += stepMs) {
		const failed4 = total(clientErrors, time);
		const failed5 = total(serverErrors, time);
		rows.push({
			time,
			ok: Math.max(0, total(requests, time) - failed4 - failed5),
			clientErrors: failed4,
			serverErrors: failed5,
			p50: p50.get(time),
			p95: p95.get(time),
			bytesOut: total(bytesOut, time),
			bytesIn: total(bytesIn, time),
		});
	}
	return rows;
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

/** The newest reading of a gauge; undefined when it has none. */
export function latestGauge(series: readonly MetricSeries[] | undefined): number | undefined {
	let latest: { time: number; value: number } | undefined;
	for (const s of series ?? []) {
		for (const point of s.points) {
			const time = maybeTsMs(point.timestamp);
			if (time !== undefined && (latest === undefined || time >= latest.time)) latest = { time, value: point.value };
		}
	}
	return latest?.value;
}
