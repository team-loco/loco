import { MetricGroup, type MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { formatCpu, formatMemory } from "@/lib/quantity";
import { CONTROL_PLANE } from "@/lib/system";
import { formatBytes, trafficValue } from "@/lib/traffic";

import { liveTokens, passes, type Token } from "./query";
import { REPLICA_ATTRIBUTE } from "@/lib/replica";

export interface SystemChart {
	key: string;
	title: string;
	metric: string;
	aggregation: "avg" | "min" | "max" | "rate" | "p99";
	/** The unit the axis shows after each number; empty when the card header names it. */
	unit: string;
	/** What the values count, for the card header. */
	noun: string;
	format: (value: number) => string;
	/** Multiplies each value into the unit shown, such as bytes into mebibytes. */
	scale?: number;
	/** Data-point attributes that must hold one of their values. */
	attributeIn?: { key: string; values: string[] }[];
	/** Splits the lines by this instead of the group's split. */
	split?: SystemSplit;
	/** A metric drawn dashed, one line per cluster, as the ceiling the lines rise to. */
	ceiling?: { metric: string; name: string; split?: SystemSplit };
	request?: { metric: string; name: string };
}

/** What a group's charts draw a line for: each worker cluster or each pod. */
export type SystemSplit = MetricGroup.CLUSTER | MetricGroup.POD;

export interface SystemGroup {
	key: string;
	title: string;
	/** The sender's service name, or null for the worker clusters' collectors, which name none. */
	component: string | null;
	split: SystemSplit;
	charts: SystemChart[];
}

/** The lines each chart draws before folding the rest into one. */
export const TOP_GROUPS = 7;

const perSecond = (key: string, title: string, metric: string): SystemChart => ({
	key,
	title,
	metric,
	aggregation: "rate",
	unit: "/s",
	noun: "per second",
	format: (value) => trafficValue(value, "/s"),
});

const peak = (key: string, title: string, metric: string, noun: string): SystemChart => ({
	key,
	title,
	metric,
	aggregation: "max",
	unit: "",
	noun: `${noun}, peak per bucket`,
	format: (value) => trafficValue(value, ""),
});

const MS_PER_SECOND = 1000;

/** The 99th percentile of a histogram of seconds, in milliseconds. */
const p99 = (key: string, title: string, metric: string, noun: string): SystemChart => ({
	key,
	title,
	metric,
	aggregation: "p99",
	unit: " ms",
	noun: `${noun}, p99 per bucket`,
	format: (value) => trafficValue(value, " ms"),
	scale: MS_PER_SECOND,
});

const MEBIBYTE = 2 ** 20;

/** A chart of byte counts on an axis of unit, size bytes each. */
const inBytes = (chart: SystemChart, unit: string, size: number): SystemChart => ({
	...chart,
	unit,
	scale: 1 / size,
	format: (value) => formatBytes(value * size),
});
const GIGABYTE = 1e9;
const MEGABYTE = 1e6;

/** Usage against the pod's limit, the sum of its containers' limits. */
export const CPU_VS_LIMIT: SystemChart = {
	key: "cpu",
	title: "CPU vs limit",
	metric: "k8s.pod.cpu.usage",
	aggregation: "avg",
	unit: " vCPU",
	noun: "usage / requested / limit",
	format: (value) => formatCpu(value * 1000),
	ceiling: { metric: "k8s.pod.cpu.limit.current", name: "Limit", split: MetricGroup.POD },
	request: { metric: "k8s.pod.cpu.request.current", name: "Requested" },
};

export const MEMORY_VS_LIMIT: SystemChart = {
	key: "memory",
	title: "Memory vs limit",
	metric: "k8s.pod.memory.working_set",
	aggregation: "avg",
	unit: " Mi",
	noun: "working set / requested / limit",
	format: formatMemory,
	scale: 1 / MEBIBYTE,
	ceiling: { metric: "k8s.pod.memory.limit.current", name: "Limit", split: MetricGroup.POD },
	request: { metric: "k8s.pod.memory.request.current", name: "Requested" },
};

/** OpenTelemetry's server-fault status codes for an RPC server; every other code is the caller's doing. */
export const SERVER_FAULT_CODES = [
	"UNKNOWN",
	"DEADLINE_EXCEEDED",
	"UNIMPLEMENTED",
	"INTERNAL",
	"UNAVAILABLE",
	"DATA_LOSS",
];

export const RESTARTS = peak("restarts", "Restarts", "k8s.container.restarts", "restarts");

const REPLICAS: SystemChart = {
	...peak("replicas", "Replicas", "k8s.deployment.available", "available"),
	split: MetricGroup.CLUSTER,
};

/** How close a component runs to its ceilings: each pod's use against its limits, its restarts, and replicas per cluster. */
const HEADROOM: SystemChart[] = [CPU_VS_LIMIT, MEMORY_VS_LIMIT, RESTARTS, REPLICAS];

const perMinute = (key: string, title: string, metric: string): SystemChart => ({
	key,
	title,
	metric,
	aggregation: "rate",
	unit: "/min",
	noun: "per minute",
	format: (value) => trafficValue(value, "/min"),
	scale: 60,
});

function controller(key: string, title: string, component: string): SystemGroup {
	return {
		key,
		title,
		component,
		split: MetricGroup.POD,
		charts: [
			...HEADROOM,
			{ ...peak("leader", "Leader", "leader_election_master_status", ""), noun: "1 on the leader" },
			perSecond("reconciles", "Reconciles", "controller_runtime_reconcile_total"),
			perSecond("reconcile-errors", "Reconcile errors", "controller_runtime_reconcile_errors_total"),
			p99("reconcile-latency", "Reconcile latency", "controller_runtime_reconcile_time_seconds", "reconciles"),
			peak("queue", "Work queue depth", "workqueue_depth", "items"),
		],
	};
}

export const API_GROUP: SystemGroup = {
	key: "api",
	title: "API",
	component: "loco-api",
	split: MetricGroup.POD,
	charts: [
		...HEADROOM,
		{ ...perSecond("requests", "Requests", "rpc.server.call.duration"), noun: "unary RPCs per second" },
		{
			...perSecond("failed", "Failed requests", "rpc.server.call.duration"),
			noun: "server faults per second",
			attributeIn: [{ key: "rpc.response.status_code", values: SERVER_FAULT_CODES }],
		},
		p99("latency", "Request latency", "rpc.server.call.duration", "unary RPCs"),
		{
			...peak("db-connections", "Database connections", "pgxpool.acquired_connections", "in use"),
			ceiling: { metric: "pgxpool.max_connections", name: "Pool size" },
		},
		peak("streams", "Open streams", "loco.api.streams.open", "streams"),
		perSecond("refused", "Refused streams", "loco.api.streams.refused"),
	],
};

export const OBS_PROXY_GROUP: SystemGroup = {
	key: "obs-proxy",
	title: "Observability proxy",
	component: "loco-obs-proxy",
	split: MetricGroup.POD,
	charts: [
		CPU_VS_LIMIT,
		MEMORY_VS_LIMIT,
		RESTARTS,
		{ ...REPLICAS, ceiling: { metric: "k8s.hpa.max_replicas", name: "Autoscaler maximum" } },
	],
};

export const DASHBOARD_GROUP: SystemGroup = {
	key: "ui",
	title: "Dashboard",
	component: "loco-ui",
	split: MetricGroup.POD,
	charts: HEADROOM,
};

/** The metrics Loco's components export, by the component that sends them. */
export const SYSTEM_GROUPS: SystemGroup[] = [
	API_GROUP,
	OBS_PROXY_GROUP,
	DASHBOARD_GROUP,
	controller("controller", "Application controller", "loco-controller"),
	controller("build-controller", "Build controller", "loco-build-controller"),
	{
		key: "agents",
		title: "Agents",
		component: "loco-agent",
		split: MetricGroup.CLUSTER,
		charts: [
			{
				key: "connected",
				title: "Stream connected",
				metric: "loco.agent.sync.connected",
				// min ranks the clusters connected least of the range first.
				aggregation: "min",
				unit: "%",
				noun: "lowest per bucket",
				format: (value) => trafficValue(value, "%"),
				scale: 100,
			},
			perMinute("reconnects", "Reconnects", "loco.agent.sync.reconnects"),
			perMinute("apply-failures", "Apply failures", "loco.agent.apply.failures"),
			peak("outbound", "Outbound buffer depth", "loco.agent.sync.outbound.depth", "messages"),
			peak("build-queue", "Build queue depth", "loco.agent.build.queue.depth", "operations"),
		],
	},
	{
		key: "stores",
		title: "Data stores",
		// The API samples both stores' health, one replica at a time.
		component: "loco-api",
		split: MetricGroup.CLUSTER,
		charts: [
			inBytes(
				{
					...peak("clickhouse-disk-used", "ClickHouse disk used", "loco.clickhouse.disk.used", ""),
					noun: "most on one disk",
				},
				" GB",
				GIGABYTE,
			),
			inBytes(
				{
					...peak("clickhouse-disk-free", "ClickHouse disk free", "loco.clickhouse.disk.free", ""),
					// min draws the disk with the least space left, whatever the other disks hold.
					aggregation: "min",
					noun: "least on one disk",
				},
				" GB",
				GIGABYTE,
			),
			peak("clickhouse-parts", "ClickHouse active parts", "loco.clickhouse.parts.active", "parts"),
			peak(
				"clickhouse-partition-parts",
				"Most parts in one partition",
				"loco.clickhouse.parts.max_per_partition",
				"parts",
			),
			peak("clickhouse-merges", "ClickHouse merges running", "loco.clickhouse.merges.running", "merges"),
			perMinute("clickhouse-failed-inserts", "ClickHouse failed inserts", "loco.clickhouse.inserts.failed"),
			inBytes(
				{
					...peak("postgres-size", "PostgreSQL database size", "loco.postgres.database.size", ""),
					noun: "peak per bucket",
				},
				" MB",
				MEGABYTE,
			),
			{
				...peak("postgres-connections", "PostgreSQL connections", "loco.postgres.connections", ""),
				noun: "open, dashed server maximum",
				ceiling: { metric: "loco.postgres.connections.max", name: "Maximum" },
			},
		],
	},
	{
		key: "clusters",
		title: "Worker clusters",
		component: null,
		split: MetricGroup.CLUSTER,
		charts: [
			peak("node-cpu", "Node CPU in use", "k8s.node.cpu.usage", "cores"),
			peak("node-allocatable", "Node CPU allocatable", "k8s.node.allocatable_cpu", "cores"),
		],
	},
];

/** One request a chart sends per scope: its usage, request, or limit. */
export interface SystemQuery {
	metric: string;
	aggregation: SystemChart["aggregation"];
	attributeIn: { key: string; values: string[] }[];
	split: SystemSplit;
	ceiling: string | null;
}

/** The requests a chart in group sends: its usage, request and limit, grouped by the same identity. */
export function chartQueries(chart: SystemChart, group: SystemGroup): SystemQuery[] {
	const own = {
		metric: chart.metric,
		aggregation: chart.aggregation,
		attributeIn: chart.attributeIn ?? [],
		split: chart.split ?? group.split,
		ceiling: null,
	};
	const bounds: SystemQuery[] = [];
	if (chart.request !== undefined)
		bounds.push({
			metric: chart.request.metric,
			aggregation: own.aggregation,
			attributeIn: [],
			split: own.split,
			ceiling: chart.request.name,
		});
	if (chart.ceiling !== undefined)
		bounds.push({
			metric: chart.ceiling.metric,
			aggregation: own.aggregation,
			attributeIn: [],
			split: chart.ceiling.split ?? MetricGroup.CLUSTER,
			ceiling: chart.ceiling.name,
		});
	return [own, ...bounds];
}

/** The groups the @component terms of a metrics query leave; the collectors' group has no component to name. */
export function visibleGroups(tokens: Token[]): SystemGroup[] {
	const components = liveTokens("metrics", tokens, "component");
	return SYSTEM_GROUPS.filter((g) =>
		g.component === null ? components.length === 0 : passes([g.component], components),
	);
}

export interface SystemScope {
	attributes: Record<string, string>;
	regions: string[];
	/** Keeps each region kept in its own lines, when the reader names or excludes regions. */
	byRegion: boolean;
}

/** The regions the @region terms keep: those named, or every known region, less those excluded; null without a term. */
function keptRegions(tokens: Token[], known: string[]): string[] | null {
	const terms = liveTokens("metrics", tokens, "region");
	if (terms.length === 0) return null;
	const named = terms.filter((t) => !t.neg).map((t) => t.value);
	const excluded = terms.filter((t) => t.neg);
	return (named.length > 0 ? named : known).filter((region) => passes([region], excluded));
}

/** The request each chart sends: one per @cluster value named, in the regions kept; none when every region is excluded. */
export function scopes(tokens: Token[], knownRegions: string[]): SystemScope[] {
	const clusters = new Set(liveTokens("metrics", tokens, "cluster").flatMap((t) => (t.neg ? [] : [t.value])));
	const regions = keptRegions(tokens, knownRegions);
	if (regions?.length === 0) return [];
	const attributes = clusters.size === 0 ? [{}] : [...clusters].map((cluster) => ({ cluster }));
	return attributes.map((a) => ({ attributes: a, regions: regions ?? [], byRegion: regions !== null }));
}

/** A cluster's registered name, the control plane's, or what names a sender no verified token named. */
export function clusterName(id: string, clusterNames: ReadonlyMap<string, string>): string {
	if (id === "") return "Unknown cluster";
	// observability-proxy/pkg/ingest names the sender of a request refused before a token named a cluster.
	if (id === "unauthenticated") return "Unauthenticated sender";
	if (id === CONTROL_PLANE) return "Control plane";
	return clusterNames.get(id) ?? id;
}

/** A label's value, or the fallback when the sender did not set it. */
function labelOr(series: MetricSeries, key: string, fallback: string): string {
	const value = series.labels[key] ?? "";
	return value === "" ? fallback : value;
}

/** The name a line shows: its cluster, its cluster and pod, or the rest of its request's scope, then its region. */
function seriesName(
	series: MetricSeries,
	scope: SystemScope,
	split: SystemSplit,
	clusterNames: ReadonlyMap<string, string>,
): string {
	const pods = split === MetricGroup.POD;
	const cluster = clusterName(series.labels["loco.cluster.id"] ?? "", clusterNames);
	const pod = labelOr(series, REPLICA_ATTRIBUTE, "Unknown pod");
	const scopeCluster = scope.attributes["cluster"];
	const rest = [pods ? "Other pods" : "Other clusters"];
	if (scopeCluster !== undefined) rest.push(clusterName(scopeCluster, clusterNames));
	const parts = series.rest ? rest : pods ? [cluster, pod] : [cluster];
	if (scope.byRegion) parts.push(labelOr(series, "loco.region", "Unknown region"));
	return parts.join(" · ");
}

/** Every request's lines, keyed by their request and group labels, named, and ordered by name with the rest last. */
export function namedSeries(
	results: { scope: SystemScope; series: MetricSeries[] }[],
	split: SystemSplit,
	clusterNames: ReadonlyMap<string, string>,
): { key: string; name: string; series: MetricSeries }[] {
	return results
		.flatMap(({ scope, series }, request) =>
			series.map((s) => ({
				key: JSON.stringify([request, s.rest, ...IDENTITY_LABELS.map((label) => s.labels[label] ?? "")]),
				name: seriesName(s, scope, split, clusterNames),
				series: s,
			})),
		)
		.toSorted((a, b) => Number(a.series.rest) - Number(b.series.rest) || a.name.localeCompare(b.name));
}

/** The labels that tell one line of a request from another. */
const IDENTITY_LABELS = ["loco.cluster.id", REPLICA_ATTRIBUTE, "loco.region"];

/** A colour index fixed by a line's key. */
export function lineColor(name: string): number {
	let hash = 2166136261;
	for (const char of name) hash = Math.imul(hash ^ (char.codePointAt(0) ?? 0), 16777619);
	return hash >>> 0;
}
