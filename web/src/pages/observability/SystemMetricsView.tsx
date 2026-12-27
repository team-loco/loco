import { useTimePreferences } from "@/lib/useTimePreferences";
import { useQuery } from "@connectrpc/connect-query";
import type { UseQueryResult } from "@tanstack/react-query";
import { listClusters } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { ScrollTextIcon, WaypointsIcon } from "lucide-react";

import { Section } from "@/components/design/Page";
import { isUnimplemented } from "@/lib/error-handler";
import { aroundWindow, resolveWindow, windowSpan } from "@/lib/obs-time";
import { formatHourMinute } from "@/lib/time";

import { useObs, useObsNow } from "./context";
import type { PinAction } from "./MetricChart";
import { ObsHero } from "./ObsEmpty";
import { OrgTelemetryStorage } from "./OrgTelemetryStorage";
import { chosenValues, fieldKeys, queryError, queryStr, readChoices } from "./query";
import { QueryBar, QueryErrorLine, type ValueCounts } from "./QueryBar";
import { clusterName, SYSTEM_GROUPS, type SystemChart, type SystemScope } from "./system-metrics";
import { SystemChartCard } from "./SystemChartCard";
import { PIPELINE_CHARTS } from "./telemetry-pipeline";
import { TelemetryFreshness } from "./TelemetryFreshness";
import { TelemetryPipeline, usePipelineCharts } from "./TelemetryPipeline";
import { useSystemCharts } from "./useSystemCharts";
import { ViewHeader } from "./ViewHeader";

const NOW_TICK_MS = 60_000;
const CHARTS = SYSTEM_GROUPS.flatMap((group) =>
	group.charts.map((chart) => ({ group, chart, key: `${group.key}/${chart.key}` })),
);

/** The components with a section of their own. */
const COMPONENTS = new Set(SYSTEM_GROUPS.flatMap((g) => (g.component === null ? [] : [g.component])));

/** Whether every read of a section has answered and none found data. */
function foundNothing(results: UseQueryResult<unknown[]>[]): boolean {
	return results.every((r) => r.isSuccess && r.data.length === 0);
}

/** The charts of the metrics Loco's own components export, grouped by component. */
export function SystemMetricsView() {
	const timePref = useTimePreferences();
	const { range, tokens, text, goTo } = useObs();
	const now = useObsNow(NOW_TICK_MS);
	const { from, to } = resolveWindow(range, now);
	const spanMs = windowSpan(range);
	const endMs = range.kind === "absolute" ? range.to : undefined;
	const query = queryStr(tokens, text);
	const clusters = useQuery(listClusters, {});
	const regions = [...new Set((clusters.data?.clusters ?? []).map((c) => c.region))];
	const clusterNames = new Map((clusters.data?.clusters ?? []).map((c) => [c.id, c.name]));
	const scope: SystemScope = {
		attributes: {},
		query,
		byRegion: fieldKeys(query).includes("region"),
	};
	const valueCounts: ValueCounts = (key) => {
		if (key === "component") {
			return [...COMPONENTS].map((component) => [component, 0]);
		}
		if (key === "cluster") {
			// The proxy stamps this ID on control-plane telemetry; workers use their registered IDs.
			return [
				["control-plane", 0, "Control plane"],
				...(clusters.data?.clusters ?? []).map((c): [string, number, string] => [c.id, 0, c.name]),
			];
		}
		if (key === "region") return regions.map((region) => [region, 0]);
		return [];
	};
	// A choice of components that each have a section reads only those; any other query reads every section.
	const components = chosenValues(query, "component");
	const everySection = components.length === 0 || components.some((c) => !COMPONENTS.has(c));
	const chosen = (component: string | null) => everySection || components.some((c) => c === component);
	const charts = CHARTS.filter((c) => chosen(c.group.component));
	const { results, resultsOf, seriesOf } = useSystemCharts(charts, scope, spanMs, endMs, clusterNames);
	const pipeline = usePipelineCharts(everySection ? PIPELINE_CHARTS : [], scope, spanMs, endMs, clusterNames);
	const failure = results.find((r) => r.error !== null)?.error ?? null;
	const rejected = failure === null ? null : queryError(failure, query);
	const groups = SYSTEM_GROUPS.filter(
		(group) => query === "" || !foundNothing(charts.flatMap((c, index) => (c.group === group ? resultsOf(index) : []))),
	);
	const showPipeline = query === "" || !foundNothing(pipeline.flatMap((entry) => entry.results));
	// Freshness holds a cluster and its region, so only a query that names those can narrow it.
	const named = readChoices(query, ["cluster", "region"]);
	const clusterRegions = new Map((clusters.data?.clusters ?? []).map((c) => [c.id, c.region]));
	const fresh = (id: string) => {
		if (named === null) return false;
		const region = clusterRegions.get(id)?.toLowerCase() ?? "";
		const inRegion = named.region.length === 0 || named.region.some((r) => r.toLowerCase() === region);
		const inCluster = named.cluster.length === 0 || named.cluster.includes(id);
		return inRegion && inCluster;
	};
	const actions = (t: number): PinAction[] => {
		const around = aroundWindow(t, Date.now());
		return [
			{
				key: "logs",
				icon: <ScrollTextIcon />,
				label: `Logs around ${formatHourMinute(t, timePref)}`,
				sub: "±5 minutes, same filters",
				run: () => {
					goTo("logs", { range: around, focusTs: t });
				},
			},
			{
				key: "traces",
				icon: <WaypointsIcon />,
				label: `Traces around ${formatHourMinute(t, timePref)}`,
				sub: "±5 minutes, same filters",
				run: () => {
					goTo("traces", { range: around });
				},
			},
		];
	};

	if (results.length > 0 && results.every((r) => r.error !== null && isUnimplemented(r.error))) {
		return (
			<>
				<ViewHeader />
				<ObsHero
					view="metrics"
					title="Metrics aren't available here yet"
					body="This installation has no metrics store connected. Loco's own metrics show up here once it does."
				/>
			</>
		);
	}

	if (rejected !== null) {
		return (
			<>
				<ViewHeader />
				<QueryBar valueCounts={valueCounts} />
				<QueryErrorLine error={rejected} />
			</>
		);
	}

	const card = (chart: SystemChart, index: number) => (
		<SystemChartCard
			key={charts[index]?.key}
			title={chart.title}
			noun={chart.noun}
			unit={chart.unit}
			format={chart.format}
			series={seriesOf(index)}
			results={resultsOf(index)}
			from={from}
			to={to}
			actions={actions}
		/>
	);

	return (
		<>
			<ViewHeader />
			<QueryBar valueCounts={valueCounts} />
			{groups.length === 0 && !showPipeline && <p className="m-0 text-fg3">No metrics match this query.</p>}
			{groups.map((group) => (
				<Section key={group.key} title={group.title} card={false}>
					<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
						{charts.flatMap((c, index) => (c.group === group ? [card(c.chart, index)] : []))}
					</div>
					{group.key === "stores" && <OrgTelemetryStorage />}
				</Section>
			))}
			{showPipeline && (
				<TelemetryPipeline
					entries={pipeline}
					freshness={
						named !== null && <TelemetryFreshness keep={fresh} nameOf={(id) => clusterName(id, clusterNames)} />
					}
					from={from}
					to={to}
					actions={actions}
				/>
			)}
		</>
	);
}
