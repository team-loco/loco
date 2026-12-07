import { create } from "@bufbuild/protobuf";
import { MetricGroup, MetricSeriesSchema, type MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { trafficValue } from "@/lib/traffic";
import { maybeTsMs } from "@/lib/time";

import { namedSeries, TOP_GROUPS, type SystemScope } from "./system-metrics";
import { REPLICA_ATTRIBUTE } from "@/lib/replica";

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

/** Each collector's queue as a share of its capacity. */
export const QUEUE_FILL: PipelineChart = {
	key: "queue-fill",
	title: "Collector queue fill",
	noun: "% of capacity, peak per bucket",
	unit: "%",
	aggregation: "max",
	metrics: ["otelcol_exporter_queue_size"],
	capacity: "otelcol_exporter_queue_capacity",
	format: (value) => trafficValue(value, "%"),
};

/** The telemetry pipeline's charts: the collectors' queues and failures, then the observability proxy's ingest. */
export const PIPELINE_CHARTS: PipelineChart[] = [
	QUEUE_FILL,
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
	group: MetricGroup;
}

/**
 * The reads a chart makes: its metrics, then its capacity's. Queue fill reads each collector pod's queue and
 * capacity; reads whose values add up each keep the most clusters a read can, naming the same clusters.
 */
export function chartQueries(chart: PipelineChart): PipelineQuery[] {
	if (chart.capacity !== undefined) {
		return [...chart.metrics, chart.capacity].map((metric) => ({
			metric,
			top: MAX_TOP_GROUPS,
			group: MetricGroup.POD,
		}));
	}
	const top = chart.metrics.length > 1 ? MAX_TOP_GROUPS : TOP_GROUPS;
	return chart.metrics.map((metric) => ({ metric, top, group: MetricGroup.CLUSTER }));
}

export interface PipelineLine {
	key: string;
	name: string;
	points: { t: number; v: number }[];
}

interface Line {
	key: string;
	name: string;
	scope: number;
	rest: boolean;
	points: Map<number, number>;
}

const label = (series: MetricSeries, key: string) => series.labels[key] ?? "";

/** A series' cluster identity within its request: rest or not, cluster ID and region. */
function clusterKey(series: MetricSeries, scope: number): string {
	return [scope, series.rest, label(series, "loco.cluster.id"), label(series, "loco.region")].join("/");
}

/** The cluster line a series belongs to, named like the other System charts' cluster lines. */
function clusterLine(
	series: MetricSeries,
	scope: SystemScope,
	index: number,
	clusterNames: ReadonlyMap<string, string>,
): Line {
	const cluster = create(MetricSeriesSchema, {
		rest: series.rest,
		labels: { "loco.cluster.id": label(series, "loco.cluster.id"), "loco.region": label(series, "loco.region") },
	});
	const [named] = namedSeries([{ scope, series: [cluster] }], MetricGroup.CLUSTER, clusterNames);
	return {
		key: clusterKey(series, index),
		name: named?.name ?? "",
		scope: index,
		rest: series.rest,
		points: new Map(),
	};
}

function seriesPoints(series: MetricSeries, scale: number): [number, number][] {
	return series.points.flatMap((p) => {
		const t = maybeTsMs(p.timestamp);
		return t === undefined ? [] : [[t, p.value * scale] as [number, number]];
	});
}

/**
 * One line per cluster. Most charts add up their reads' values. Queue fill divides each collector pod's queue by its
 * own capacity and shows the cluster's fullest pod; the folded pods divide by the largest capacity among them, and a
 * pod outside the capacity read's groups takes the largest capacity of that read's folded pods.
 */
export function pipelineLines(
	chart: PipelineChart,
	/** The results of each of chartQueries, one list per scope. */
	results: MetricSeries[][][],
	scopes: SystemScope[],
	clusterNames: ReadonlyMap<string, string>,
): PipelineLine[] {
	const lines = new Map<string, Line>();
	const line = (series: MetricSeries, scope: SystemScope, index: number) => {
		const key = clusterKey(series, index);
		const found = lines.get(key) ?? clusterLine(series, scope, index, clusterNames);
		lines.set(key, found);
		return found;
	};
	if (chart.capacity === undefined) {
		for (const list of results) {
			scopes.forEach((scope, index) => {
				for (const series of list[index] ?? []) {
					const target = line(series, scope, index);
					for (const [t, v] of seriesPoints(series, chart.scale ?? 1)) {
						target.points.set(t, (target.points.get(t) ?? 0) + v);
					}
				}
			});
		}
	} else {
		const [sizes = [], capacities = []] = results;
		scopes.forEach((scope, index) => {
			const group = sizes[index] ?? [];
			const podKey = (series: MetricSeries) => `${clusterKey(series, index)}/${label(series, REPLICA_ATTRIBUTE)}`;
			const caps = capacities[index] ?? [];
			const named = new Set(group.filter((s) => !s.rest).map(podKey));
			const folded = peak(caps.filter((c) => c.rest || !named.has(podKey(c))));
			const restCapacity = peak(caps.filter((c) => c.rest));
			for (const series of group) {
				const own = series.rest ? undefined : caps.find((c) => !c.rest && podKey(c) === podKey(series));
				const limits = own === undefined ? (series.rest ? folded : restCapacity) : new Map(seriesPoints(own, 1));
				const target = line(series, scope, index);
				for (const [t, v] of seriesPoints(series, 1)) {
					const limit = limits.get(t) ?? 0;
					if (limit > 0) target.points.set(t, Math.max(target.points.get(t) ?? 0, (v / limit) * PERCENT));
				}
			}
		});
	}
	return [...lines.values()]
		.toSorted((a, b) => Number(a.rest) - Number(b.rest) || a.name.localeCompare(b.name))
		.map(({ key, name, points }) => ({ key, name, points: [...points].map(([t, v]) => ({ t, v })) }));
}

/** The largest of the series' values at each time. */
function peak(series: MetricSeries[]): Map<number, number> {
	const largest = new Map<number, number>();
	for (const s of series) {
		for (const [t, v] of seriesPoints(s, 1)) largest.set(t, Math.max(largest.get(t) ?? 0, v));
	}
	return largest;
}
