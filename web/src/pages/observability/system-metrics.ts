import { MetricGroup, type MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { trafficValue } from "@/lib/traffic";

import { liveTokens, passes, type Token } from "./query";

export interface SystemChart {
	key: string;
	title: string;
	metric: string;
	aggregation: "avg" | "max" | "rate";
	/** The unit the axis shows after each number; empty when the card header names it. */
	unit: string;
	/** What the values count, for the card header. */
	noun: string;
	format: (value: number) => string;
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

function controller(key: string, title: string, component: string): SystemGroup {
	return {
		key,
		title,
		component,
		split: MetricGroup.POD,
		charts: [
			perSecond("reconciles", "Reconciles", "controller_runtime_reconcile_total"),
			perSecond("reconcile-errors", "Reconcile errors", "controller_runtime_reconcile_errors_total"),
			peak("queue", "Work queue depth", "workqueue_depth", "items"),
		],
	};
}

/** The metrics Loco's components export, by the component that sends them. */
export const SYSTEM_GROUPS: SystemGroup[] = [
	{
		key: "api",
		title: "API",
		component: "loco-api",
		split: MetricGroup.POD,
		charts: [
			peak("streams", "Open streams", "loco.api.streams.open", "streams"),
			perSecond("refused", "Refused streams", "loco.api.streams.refused"),
		],
	},
	controller("controller", "Application controller", "loco-controller"),
	controller("build-controller", "Build controller", "loco-build-controller"),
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

/** The ID Loco's ingestion stamps on the control plane's own telemetry. */
const CONTROL_PLANE = "control-plane";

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
	const pod = labelOr(series, "k8s.pod.name", "Unknown pod");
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
const IDENTITY_LABELS = ["loco.cluster.id", "k8s.pod.name", "loco.region"];

/** A colour index fixed by a line's key. */
export function lineColor(name: string): number {
	let hash = 2166136261;
	for (const char of name) hash = Math.imul(hash ^ (char.codePointAt(0) ?? 0), 16777619);
	return hash >>> 0;
}
