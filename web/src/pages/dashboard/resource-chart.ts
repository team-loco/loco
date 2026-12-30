import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import { ResourceMetric } from "@gen/loco/user/v1/preferences_pb";

import { BYTES_PER_MI, MILLI_PER_CORE, formatCpu, formatMemoryMiB } from "@/lib/quantity";
import { TRAFFIC_METRICS, trafficValue } from "@/lib/traffic";
import { errorPercentSeries, regionalSeries } from "@/pages/observability/metric-series";

interface Read {
	metricName: string;
	aggregation: string;
	attributes?: Record<string, string>;
}

/** How one metric of a resource is read and written. */
export interface ChartMetric {
	/** As the card's title writes it after the resource's name. */
	name: string;
	/** The unit of the chart's axis, as the Metrics page writes it. */
	unit: string;
	/** One read, or the requests and the errors among them for a share of requests. */
	reads: readonly Read[];
	/** The metric holding each replica's limit; only CPU and memory have one. */
	limit?: string;
	/** Raw values per axis unit. */
	divisor: number;
	format: (value: number) => string;
	/** What the current value is, after it. */
	note: string;
}

const CPU: ChartMetric = {
	name: "CPU",
	unit: " vCPU",
	reads: [{ metricName: "k8s.pod.cpu.usage", aggregation: "avg" }],
	limit: "k8s.pod.cpu.limit.current",
	divisor: 1,
	format: (cores) => formatCpu(cores * MILLI_PER_CORE),
	note: "per replica now",
};

export const CHART_METRICS: Record<ResourceMetric, ChartMetric> = {
	[ResourceMetric.UNSPECIFIED]: CPU,
	[ResourceMetric.CPU]: CPU,
	[ResourceMetric.MEMORY]: {
		name: "memory",
		unit: " MiB",
		reads: [{ metricName: "k8s.pod.memory.working_set", aggregation: "avg" }],
		limit: "k8s.pod.memory.limit.current",
		divisor: BYTES_PER_MI,
		format: formatMemoryMiB,
		note: "per replica now",
	},
	[ResourceMetric.REQUESTS]: {
		name: "requests",
		unit: " req/s",
		reads: [TRAFFIC_METRICS[0]],
		divisor: 1,
		format: (v) => trafficValue(v, " req/s"),
		note: "now",
	},
	[ResourceMetric.ERRORS]: {
		name: "errors",
		unit: "%",
		reads: [TRAFFIC_METRICS[0], TRAFFIC_METRICS[1]],
		divisor: 1,
		format: (v) => trafficValue(v, "%"),
		note: "of requests are 5xx now",
	},
	[ResourceMetric.LATENCY]: {
		name: "latency, p95",
		unit: "ms",
		reads: [TRAFFIC_METRICS[3]],
		divisor: 1,
		format: (v) => trafficValue(v, " ms"),
		note: "now, p95",
	},
};

export interface Point {
	t: number;
	v: number;
}

function regions(series: readonly MetricSeries[], divisor: number) {
	return regionalSeries([...series], new Map(), new Map(), divisor);
}

/** The metric's line from the answers to its reads, in order. */
export function usagePoints(metric: ChartMetric, answers: readonly (readonly MetricSeries[])[]): Point[] {
	const [first = [], second] = answers.map((series) => regions(series, metric.divisor));
	const line = second === undefined ? first : errorPercentSeries(first, second);
	return line[0]?.points ?? [];
}

/** The limit over time, only where every region that reports one reports the same. */
export function limitPoints(metric: ChartMetric, series: readonly MetricSeries[]): Point[] {
	const byTime = Map.groupBy(
		regions(series, metric.divisor).flatMap((region) => region.points),
		(point) => point.t,
	);
	return [...byTime]
		.flatMap(([t, all]) => (all.every((point) => point.v === all[0]!.v) ? [{ t, v: all[0]!.v }] : []))
		.toSorted((a, b) => a.t - b.t);
}

/** The limit at the newest bucket, undefined where its regions differ or the line has stopped. */
export function currentLimit(
	metric: ChartMetric,
	series: readonly MetricSeries[],
	endMs: number,
	stepMs: number,
): number | undefined {
	const newest = Math.max(...regions(series, metric.divisor).flatMap((region) => region.points.map((p) => p.t)));
	const agreed = limitPoints(metric, series).filter((point) => point.t === newest);
	return currentValue(agreed, endMs, stepMs);
}

/** How long after its bucket ends a sample may still be arriving. */
const INGEST_LAG_MS = 60_000;

/** The newest value, or undefined once the line has stopped. */
export function currentValue(line: readonly Point[], endMs: number, stepMs: number): number | undefined {
	const last = line.at(-1);
	return last !== undefined && last.t >= endMs - 2 * stepMs - INGEST_LAG_MS ? last.v : undefined;
}
