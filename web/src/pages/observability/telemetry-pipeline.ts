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
	/** Data-point attribute filters; each metric is read once per filter and the reads add up. */
	filters?: Record<string, string>[];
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
	{
		...perSecond("unavailable", "Ingest 503s", "requests", ["loco.ingest.failed_requests"]),
		filters: ["token_expired", "auth_unavailable", "storage_unavailable"].map((reason) => ({ reason })),
	},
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
	attributes: Record<string, string>;
	top: number;
}

/** The reads a chart's lines add up. */
function valueQueries(chart: PipelineChart): PipelineQuery[] {
	const filters = chart.filters ?? [{}];
	return chart.metrics.flatMap((metric) => filters.map((attributes) => ({ metric, attributes, top: TOP_GROUPS })));
}

/** The reads a chart makes: its values, then its capacity's, which keeps the most clusters a read can. */
export function chartQueries(chart: PipelineChart): PipelineQuery[] {
	const values = valueQueries(chart);
	if (chart.capacity === undefined) return values;
	return [...values, { metric: chart.capacity, attributes: {}, top: MAX_TOP_GROUPS }];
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
 * One line per cluster, adding up the chart's metrics, or as a percentage of the capacity at the same time. A
 * cluster outside the capacity read's groups takes the largest capacity of its request's folded clusters.
 */
export function pipelineLines(
	chart: PipelineChart,
	/** The results of each of chartQueries, one list per scope. */
	results: MetricSeries[][][],
	scopes: SystemScope[],
	clusterNames: ReadonlyMap<string, string>,
): PipelineLine[] {
	const count = valueQueries(chart).length;
	const values = mergeLines(results.slice(0, count), scopes, clusterNames, chart.scale ?? 1);
	const capacities = [...mergeLines(results.slice(count), scopes, clusterNames, 1).values()];
	return [...values.values()].map((line) => {
		if (chart.capacity === undefined) return { name: line.name, points: points(line.points) };
		const capacity =
			capacities.find((c) => c.name === line.name) ?? capacities.find((c) => c.rest && c.scope === line.scope);
		const shares = [...line.points].flatMap(([t, v]) => {
			const limit = capacity?.points.get(t) ?? 0;
			return limit > 0 ? [{ t, v: (v / limit) * PERCENT }] : [];
		});
		return { name: line.name, points: shares };
	});
}

function points(values: Map<number, number>): { t: number; v: number }[] {
	return [...values].map(([t, v]) => ({ t, v }));
}
