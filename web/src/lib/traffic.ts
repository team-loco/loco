import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import { maybeTsMs } from "@/lib/time";

/** Requests, 5xx errors and bytes as per-second rates, then p95 latency. */
export const TRAFFIC_METRICS = [
	{ metricName: "cluster.upstream_rq_completed", aggregation: "rate" },
	{
		metricName: "cluster.upstream_rq_xx",
		aggregation: "rate",
		attributes: { "envoy.response_code_class": "5" },
	},
	{ metricName: "cluster.upstream_cx_rx_bytes_total", aggregation: "rate" },
	{ metricName: "cluster.upstream_rq_time", aggregation: "p95" },
] as const;

/** The same requests, 5xx errors and bytes as whole counts per bucket. */
export const TRAFFIC_COUNT_METRICS = TRAFFIC_METRICS.slice(0, 3).map((metric) => ({
	...metric,
	aggregation: "increase",
}));

export interface TrafficPoint {
	resourceId: string;
	time: number;
	requests?: number;
	errors?: number;
	bytes?: number;
	latency?: number;
}

const TRAFFIC_FIELDS = ["requests", "errors", "bytes", "latency"] as const;

export function trafficPoints(metrics: (MetricSeries[] | undefined)[]): TrafficPoint[] {
	const points = new Map<string, TrafficPoint>();
	metrics.forEach((series, index) => {
		const field = TRAFFIC_FIELDS[index];
		if (field === undefined) return;
		for (const s of series ?? []) {
			for (const p of s.points) {
				const time = maybeTsMs(p.timestamp);
				if (time === undefined) continue;
				const key = `${s.resourceId}/${String(time)}`;
				const point = points.get(key) ?? { resourceId: s.resourceId, time };
				point[field] = p.value;
				points.set(key, point);
			}
		}
	});
	if (metrics[1] !== undefined) {
		for (const point of points.values()) {
			if (point.requests !== undefined && point.errors === undefined) point.errors = 0;
		}
	}
	return [...points.values()].toSorted((a, b) => a.time - b.time);
}

export function latestTraffic(points: TrafficPoint[], resourceId?: string): TrafficPoint | undefined {
	const matching = points.filter((point) => resourceId === undefined || point.resourceId === resourceId);
	if (matching.length === 0) return undefined;
	const result: TrafficPoint = { resourceId: resourceId ?? "", time: Math.max(...matching.map((point) => point.time)) };
	const fields = resourceId === undefined ? (["requests", "errors", "bytes"] as const) : TRAFFIC_FIELDS;
	for (const field of fields) {
		const withField = matching.filter((point) => point[field] !== undefined);
		const time = Math.max(...withField.map((point) => point.time));
		for (const point of withField) {
			if (point.time === time) result[field] = (result[field] ?? 0) + (point[field] ?? 0);
		}
	}
	return result;
}

const SMALLEST_SHOWN = 0.01;
const MS_PER_SECOND = 1000;
const AXIS_INTERVALS = 4;
const MIN_AXIS_TOP = 3 * SMALLEST_SHOWN;
const NICE_STEPS = [1, 2, 2.5, 5, 10];
const MAX_AXIS_DIGITS = 6;

/** Milliseconds from one second up read as seconds. */
function inSeconds(value: number, unit: string): { value: number; unit: string } {
	return unit.trim() === "ms" && Math.abs(value) >= MS_PER_SECOND
		? { value: value / MS_PER_SECOND, unit: " s" }
		: { value, unit };
}

/** The unit of a request count, which reads " request" for exactly one. */
export const REQUESTS_UNIT = " requests";

/** " request" for exactly one, otherwise the unit as given. */
function countUnit(value: number, unit: string): string {
	return Math.abs(value - 1) < 0.005 && unit === REQUESTS_UNIT ? " request" : unit;
}

/** A traffic value and its unit, kept apart; the number is "—" without a value. */
export function trafficParts(value: number | undefined, unit: string): { number: string; unit: string } {
	if (value === undefined) return { number: "—", unit: "" };
	const shown = inSeconds(value, unit);
	if (shown.value > 0 && shown.value < SMALLEST_SHOWN)
		return { number: `<${String(SMALLEST_SHOWN)}`, unit: shown.unit };
	const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2, notation: "compact" }).format(
		shown.value,
	);
	return { number, unit: countUnit(shown.value, shown.unit) };
}

export function trafficValue(value: number | undefined, unit: string): string {
	const { number, unit: shown } = trafficParts(value, unit);
	return `${number}${shown}`;
}

function niceStep(raw: number): number {
	const magnitude = 10 ** Math.floor(Math.log10(raw));
	return (NICE_STEPS.find((step) => step * magnitude >= raw) ?? 10) * magnitude;
}

function fractionDigits(step: number): number {
	for (let digits = 0; digits < MAX_AXIS_DIGITS; digits++) {
		if (Math.abs(Number(step.toFixed(digits)) - step) < step * 1e-9) return digits;
	}
	return MAX_AXIS_DIGITS;
}

/** Evenly spaced y ticks from zero to `max` in `unit`, each labelled with enough digits to differ from its neighbours. */
export function trafficAxis(
	peak: number,
	unit: string,
): { ticks: number[]; top: number; format: (value: number) => string } {
	const max = peak > 0 ? Math.max(peak, MIN_AXIS_TOP) : 0;
	const scale = unit.trim() === "ms" && max >= MS_PER_SECOND ? MS_PER_SECOND : 1;
	// The headline and tooltip carry the unit of a count; its axis shows the bare number.
	const shownUnit = unit === REQUESTS_UNIT ? "" : scale === 1 ? unit : " s";
	const step = niceStep(max > 0 ? max / scale / AXIS_INTERVALS : 1);
	const count = max > 0 ? Math.ceil(max / scale / step) : 1;
	const ticks = Array.from({ length: count + 1 }, (_, i) => Number((i * step * scale).toPrecision(12)));
	const digits = fractionDigits(step);
	// Memory keeps its thousands separators so the axis reads like the headline: "4,096 MiB".
	const compact = step >= MS_PER_SECOND && unit.trim() !== "MiB";
	const format = new Intl.NumberFormat(undefined, {
		maximumFractionDigits: compact ? 1 : digits,
		notation: compact ? "compact" : "standard",
	});
	return {
		ticks,
		top: count * step * scale,
		format: (value) => `${format.format(value / scale)}${shownUnit}`,
	};
}

export type TrafficField = "requests" | "errors" | "bytes";

export interface TrafficWindow {
	startMs: number;
	endMs: number;
}

/** Sums each resource's per-bucket counts. */
export function trafficTotals(points: TrafficPoint[], field: TrafficField): Map<string, number> {
	const totals = new Map<string, number>();
	for (const point of points) {
		const count = point[field];
		if (count !== undefined) totals.set(point.resourceId, (totals.get(point.resourceId) ?? 0) + count);
	}
	return totals;
}

export function sumTotals(totals: Map<string, number>): number | undefined {
	return totals.size === 0 ? undefined : [...totals.values()].reduce((a, b) => a + b, 0);
}

/** One value per bucket, summed across resources or for one resource, oldest first. */
export function trafficSeries(points: TrafficPoint[], field: TrafficField, resourceId?: string): number[] {
	const buckets = new Map<number, number>();
	for (const point of points) {
		const value = point[field];
		if (value === undefined || (resourceId !== undefined && point.resourceId !== resourceId)) continue;
		buckets.set(point.time, (buckets.get(point.time) ?? 0) + value);
	}
	return [...buckets.entries()].toSorted((a, b) => a[0] - b[0]).map(([, value]) => value);
}

/** One value per `stepMs` bucket across the whole window, summed across resources, with zero for buckets without data. */
export function windowSeries(
	points: TrafficPoint[],
	field: TrafficField,
	stepMs: number,
	window: TrafficWindow,
): number[] {
	const buckets = new Map<number, number>();
	for (const point of points) {
		const value = point[field];
		if (value !== undefined) buckets.set(point.time, (buckets.get(point.time) ?? 0) + value);
	}
	const values: number[] = [];
	for (let t = Math.floor(window.startMs / stepMs) * stepMs; t < window.endMs; t += stepMs)
		values.push(buckets.get(t) ?? 0);
	return values;
}

/** The change from `prior` to `current` as "↑ 6.2%", "0%" when it rounds to zero, or undefined when there is nothing to compare. */
export function changeLabel(current: number | undefined, prior: number | undefined): string | undefined {
	if (current === undefined || prior === undefined || prior === 0) return undefined;
	const pct = ((current - prior) / prior) * 100;
	const shown = Math.abs(pct).toFixed(Math.abs(pct) < 10 ? 1 : 0);
	if (Number(shown) === 0) return "0%";
	return `${pct < 0 ? "↓" : "↑"} ${shown}%`;
}

const compact = new Intl.NumberFormat("en-US", { maximumFractionDigits: 1, notation: "compact" });
const BYTE_UNITS = ["B", "KB", "MB", "GB", "TB"];

/** Formats a request or error count as a whole number. */
export function formatCompact(value: number): string {
	return compact.format(Math.round(value));
}

export function formatBytes(value: number): string {
	let n = value;
	let unit = 0;
	while (n >= 1000 && unit < BYTE_UNITS.length - 1) {
		n /= 1000;
		unit++;
	}
	return `${n.toFixed(n >= 100 || unit === 0 ? 0 : 1)} ${BYTE_UNITS[unit] ?? ""}`;
}
