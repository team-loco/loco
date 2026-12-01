import { MetricGroup, type MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { trafficValue } from "@/lib/traffic";
import { maybeTsMs, shortDurationLabel } from "@/lib/time";

import { namedSeries, OTHER_CLUSTERS, TOP_GROUPS } from "./system-metrics";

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
	aggregation: "max" | "min" | "rate" | "p95";
	/** Metrics whose values add up on each cluster's line. */
	metrics: string[];
	/** A metric each cluster's value is shown as a percentage of. */
	capacity?: string;
	attributes?: Record<string, string>;
	/** Multiplies each value; insert latency arrives in seconds and shows in milliseconds. */
	scale?: number;
	/** Clusters drawn before the rest folds into one line. */
	top?: number;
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
		attributes: { "http.response.status_code": "503" },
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
	{
		key: "since-received",
		title: "Time since last data",
		noun: "newest across proxy replicas",
		unit: "s",
		aggregation: "min",
		metrics: ["loco.ingest.since_last_received"],
		// min ranks the freshest first; keeping the most groups leaves the fewest clusters in the rest.
		top: MAX_TOP_GROUPS,
		format: (value) => shortDurationLabel(value * MS_PER_SECOND),
	},
];

/** The metrics a chart queries, each with the groups it keeps: its own, then its capacity's. */
export function chartQueries(chart: PipelineChart): { metric: string; top: number }[] {
	const own = chart.metrics.map((metric) => ({
		metric,
		top: chart.top ?? TOP_GROUPS,
	}));
	return chart.capacity === undefined ? own : [...own, { metric: chart.capacity, top: MAX_TOP_GROUPS }];
}

export interface PipelineLine {
	key: string;
	name: string;
	points: { t: number; v: number }[];
}

interface MergedLine {
	scope: number;
	name: string;
	points: Map<number, number>;
}

/** Each scope's lines by name, adding up the series of every list. */
function mergeLines(
	lists: MetricSeries[][][],
	clusterNames: ReadonlyMap<string, string>,
	scale: number,
): Map<string, MergedLine> {
	const merged = new Map<string, MergedLine>();
	for (const scopes of lists) {
		scopes.forEach((list, scope) => {
			for (const { name, series } of namedSeries([list], MetricGroup.CLUSTER, clusterNames)) {
				const key = `${String(scope)}/${name}`;
				const line = merged.get(key) ?? {
					scope,
					name,
					points: new Map<number, number>(),
				};
				for (const point of series.points) {
					const t = maybeTsMs(point.timestamp);
					if (t !== undefined) line.points.set(t, (line.points.get(t) ?? 0) + point.value * scale);
				}
				merged.set(key, line);
			}
		});
	}
	return merged;
}

/**
 * One line per cluster, adding up the chart's metrics, or as a percentage of the capacity at the same time. A
 * cluster outside the capacity query's groups takes the largest capacity of the clusters folded together.
 */
export function pipelineLines(
	chart: PipelineChart,
	/** The results of each of chartQueries, one list per scope. */
	results: MetricSeries[][][],
	clusterNames: ReadonlyMap<string, string>,
): PipelineLine[] {
	const values = mergeLines(results.slice(0, chart.metrics.length), clusterNames, chart.scale ?? 1);
	const capacities = mergeLines(results.slice(chart.metrics.length), clusterNames, 1);
	return [...values].map(([key, line]) => {
		if (chart.capacity === undefined) return { key, name: line.name, points: points(line.points) };
		const capacity = capacities.get(key) ?? capacities.get(`${String(line.scope)}/${OTHER_CLUSTERS}`);
		const shares = [...line.points].flatMap(([t, v]) => {
			const limit = capacity?.points.get(t) ?? 0;
			return limit > 0 ? [{ t, v: (v / limit) * PERCENT }] : [];
		});
		return { key, name: line.name, points: shares };
	});
}

function points(values: Map<number, number>): { t: number; v: number }[] {
	return [...values].map(([t, v]) => ({ t, v }));
}
