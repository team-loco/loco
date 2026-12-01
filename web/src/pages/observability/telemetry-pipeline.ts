import { MetricGroup, type MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { trafficValue } from "@/lib/traffic";
import { maybeTsMs } from "@/lib/time";

import { namedSeries, TOP_GROUPS, type SystemScope } from "./system-metrics";

const PERCENT = 100;
/** The most groups one query keeps. */
const MAX_TOP_GROUPS = 100;
const MS_PER_SECOND = 1000;

export interface PipelineChart {
	key: string;
	title: string;
	/** What the values count, for the card header. */
	noun: string;
	unit: string;
	aggregation: "max" | "rate" | "p95";
	/** Metrics whose values add up on each cluster's line. */
	metrics: string[];
	/** A metric each cluster's value is shown as a percentage of. */
	capacity?: string;
	/** Multiplies each value; insert latency arrives in seconds and shows in milliseconds. */
	scale?: number;
	format: (value: number) => string;
}

const perSecond = (key: string, title: string, noun: string, metrics: string[]): PipelineChart => ({
	key,
	title,
	noun: `${noun} per second`,
	unit: "/s",
	aggregation: "rate",
	metrics,
	format: (value) => trafficValue(value, "/s"),
});

const perSignal = (prefix: string) => ["log_records", "spans", "metric_points"].map((signal) => `${prefix}_${signal}`);

/** The telemetry pipeline's charts: the collectors' queues and failures, then the observability proxy's ingest. */
export const PIPELINE_CHARTS: PipelineChart[] = [
	{
		key: "queue-fill",
		title: "Collector queue fill",
		noun: "% of capacity, peak per bucket",
		unit: "%",
		aggregation: "max",
		metrics: ["otelcol_exporter_queue_size"],
		capacity: "otelcol_exporter_queue_capacity",
		format: (value) => trafficValue(value, "%"),
	},
	perSecond("send-failures", "Collector send failures", "records dropped", perSignal("otelcol_exporter_send_failed")),
	perSecond("refused", "Collector refused records", "records", perSignal("otelcol_receiver_refused")),
	perSecond("ingested", "Ingested records", "records", ["loco.ingest.records"]),
	perSecond("refused-requests", "Refused export requests", "requests, 503s included", ["loco.ingest.failed_requests"]),
	{
		key: "insert-latency",
		title: "Insert latency",
		noun: "p95 per bucket",
		unit: "ms",
		aggregation: "p95",
		metrics: ["loco.ingest.insert.duration"],
		scale: MS_PER_SECOND,
		format: (value) => trafficValue(value, " ms"),
	},
];

export interface PipelineQuery {
	metric: string;
	top: number;
}

/** The reads a chart makes: its metrics, then its capacity's, which keeps the most clusters a read can. */
export function chartQueries(chart: PipelineChart): PipelineQuery[] {
	// Reads whose values add up each keep the most clusters a read can, naming the same clusters.
	const top = chart.metrics.length > 1 ? MAX_TOP_GROUPS : TOP_GROUPS;
	const values = chart.metrics.map((metric) => ({ metric, top }));
	if (chart.capacity === undefined) return values;
	return [...values, { metric: chart.capacity, top: MAX_TOP_GROUPS }];
}

export interface PipelineLine {
	name: string;
	points: { t: number; v: number }[];
}

interface MergedLine {
	scope: number;
	name: string;
	rest: boolean;
	points: Map<number, number>;
}

/** Every request's lines by name, adding up the series of every list. */
function mergeLines(
	lists: MetricSeries[][][],
	scopes: SystemScope[],
	clusterNames: ReadonlyMap<string, string>,
	scale: number,
): Map<string, MergedLine> {
	const merged = new Map<string, MergedLine>();
	for (const list of lists) {
		scopes.forEach((scope, index) => {
			const named = namedSeries([{ scope, series: list[index] ?? [] }], MetricGroup.CLUSTER, clusterNames);
			for (const { name, series } of named) {
				const line = merged.get(name) ?? { scope: index, name, rest: series.rest, points: new Map<number, number>() };
				for (const point of series.points) {
					const t = maybeTsMs(point.timestamp);
					if (t !== undefined) line.points.set(t, (line.points.get(t) ?? 0) + point.value * scale);
				}
				merged.set(name, line);
			}
		});
	}
	return merged;
}

/**
 * One line per cluster, adding up the chart's metrics, or as a percentage of the capacity at the same time. The
 * rest line divides by the largest capacity of the clusters it folds; a cluster outside the capacity read's groups
 * takes the largest capacity of that read's folded clusters.
 */
export function pipelineLines(
	chart: PipelineChart,
	/** The results of each of chartQueries, one list per scope. */
	results: MetricSeries[][][],
	scopes: SystemScope[],
	clusterNames: ReadonlyMap<string, string>,
): PipelineLine[] {
	const count = chart.metrics.length;
	const values = mergeLines(results.slice(0, count), scopes, clusterNames, chart.scale ?? 1);
	const capacities = [...mergeLines(results.slice(count), scopes, clusterNames, 1).values()];
	const named = new Set([...values.values()].flatMap((line) => (line.rest ? [] : [line.name])));
	return [...values.values()].map((line) => {
		if (chart.capacity === undefined) return { name: line.name, points: points(line.points) };
		const capacity = line.rest
			? largest(capacities.filter((c) => c.scope === line.scope && !named.has(c.name)))
			: (capacities.find((c) => c.name === line.name) ?? capacities.find((c) => c.rest && c.scope === line.scope));
		const shares = [...line.points].flatMap(([t, v]) => {
			const limit = capacity?.points.get(t) ?? 0;
			return limit > 0 ? [{ t, v: (v / limit) * PERCENT }] : [];
		});
		return { name: line.name, points: shares };
	});
}

/** The largest of the lines' values at each time, the capacity of the clusters a rest line folds together. */
function largest(lines: MergedLine[]): MergedLine | undefined {
	const first = lines[0];
	if (first === undefined) return undefined;
	const peak = new Map<number, number>();
	for (const line of lines) {
		for (const [t, v] of line.points) peak.set(t, Math.max(peak.get(t) ?? 0, v));
	}
	return { ...first, points: peak };
}

function points(values: Map<number, number>): { t: number; v: number }[] {
	return [...values].map(([t, v]) => ({ t, v }));
}
