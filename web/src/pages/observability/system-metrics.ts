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
export const TOP_GROUPS = 10;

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
	const clusters = liveTokens("metrics", tokens, "cluster").filter((t) => !t.neg);
	const regions = keptRegions(tokens, knownRegions);
	if (regions?.length === 0) return [];
	const attributes = clusters.length === 0 ? [{}] : clusters.map((cluster) => ({ cluster: cluster.value }));
	return attributes.map((a) => ({ attributes: a, regions: regions ?? [] }));
}

/** The ID Loco's ingestion stamps on the control plane's own telemetry. */
const CONTROL_PLANE = "control-plane";

/** The name a split line shows: the cluster's name, the pod's name, or the rest folded together. */
export function seriesName(
	series: MetricSeries,
	split: SystemSplit,
	clusterNames: ReadonlyMap<string, string>,
): string {
	if (split === MetricGroup.POD) return series.rest ? "Other pods" : (series.labels["k8s.pod.name"] ?? "");
	if (series.rest) return "Other clusters";
	const id = series.labels["loco.cluster.id"] ?? "";
	return id === CONTROL_PLANE ? "Control plane" : (clusterNames.get(id) ?? id);
}

/** Each scope's lines, named and ordered by name with the rest last, so a line keeps its colour across refreshes. */
export function namedSeries(
	results: MetricSeries[][],
	split: SystemSplit,
	clusterNames: ReadonlyMap<string, string>,
): { key: string; name: string; series: MetricSeries }[] {
	return results
		.flatMap((list, scope) =>
			list.map((series) => {
				const name = seriesName(series, split, clusterNames);
				return { key: `${String(scope)}/${String(series.rest)}/${name}`, name, series };
			}),
		)
		.toSorted((a, b) => Number(a.series.rest) - Number(b.series.rest) || a.name.localeCompare(b.name));
}
