import { useTimePreferences } from "@/lib/useTimePreferences";
import { useQuery, useTransport } from "@connectrpc/connect-query";
import { listClusters } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { useQueries } from "@tanstack/react-query";
import { ScrollTextIcon, WaypointsIcon } from "lucide-react";

import { Section } from "@/components/design/Page";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { isUnimplemented } from "@/lib/error-handler";
import { aroundWindow, resolveWindow, windowSpan } from "@/lib/obs-time";
import { maybeTsMs, formatHourMinute } from "@/lib/time";

import { seriesColor, useObs, useObsNow } from "./context";
import type { ChartSeries, PinAction } from "./MetricChart";
import { ObsHero } from "./ObsEmpty";
import { OrgTelemetryStorage } from "./OrgTelemetryStorage";
import { QueryBar, type ValueCounts } from "./QueryBar";
import {
	chartQueries,
	lineColor,
	namedSeries,
	scopes,
	SYSTEM_GROUPS,
	TOP_GROUPS,
	visibleGroups,
	type SystemChart,
} from "./system-metrics";
import { SystemChartCard } from "./SystemChartCard";
import { TelemetryPipeline } from "./TelemetryPipeline";
import { ViewHeader } from "./ViewHeader";

const NOW_TICK_MS = 60_000;

/** The charts of the metrics Loco's own components export, grouped by component. */
export function SystemMetricsView() {
	const timePref = useTimePreferences();
	const transport = useTransport();
	const { range, tokens, goTo } = useObs();
	const now = useObsNow(NOW_TICK_MS);
	const { from, to } = resolveWindow(range, now);
	const spanMs = windowSpan(range);
	const endMs = range.kind === "absolute" ? range.to : undefined;
	const groups = visibleGroups(tokens);
	const clusters = useQuery(listClusters, {});
	const regions = [...new Set((clusters.data?.clusters ?? []).map((c) => c.region))];
	const clusterNames = new Map((clusters.data?.clusters ?? []).map((c) => [c.id, c.name]));
	const scoped = scopes(tokens, regions);
	const valueCounts: ValueCounts = (key) => {
		if (key === "component") {
			const components = new Set(SYSTEM_GROUPS.flatMap((g) => (g.component === null ? [] : [g.component])));
			return [...components].map((component) => [component, 0]);
		}
		if (key === "cluster") {
			// The proxy stamps this ID on control-plane telemetry; workers use their registered IDs.
			return [
				["control-plane", 0],
				...(clusters.data?.clusters ?? []).map((c): [string, number, string] => [c.id, 0, c.name]),
			];
		}
		if (key === "region") return regions.map((region) => [region, 0]);
		return [];
	};
	const charts = groups.flatMap((group) =>
		group.charts.map((chart) => ({ group, chart, key: `${group.key}/${chart.key}` })),
	);
	const requests = charts.flatMap(({ group, chart }, index) =>
		chartQueries(chart, group).flatMap((query, q) => scoped.map((scope) => ({ index, q, group, scope, query }))),
	);
	const results = useQueries({
		queries: requests.map(({ group, scope, query }) =>
			metricsQueryOptions(transport, {
				workspaceId: "",
				installation: true,
				environmentId: "",
				resourceIds: [],
				spanMs,
				endMs,
				metricName: query.metric,
				aggregation: query.aggregation,
				regions: scope.regions,
				byRegion: scope.byRegion,
				attributes: group.component === null ? scope.attributes : { component: group.component, ...scope.attributes },
				attributeIn: query.attributeIn,
				groupBy: query.split,
				topGroups: TOP_GROUPS,
			}),
		),
	});
	const resultsOf = (index: number) => results.filter((_, i) => requests[i]?.index === index);
	const seriesOf = (index: number): ChartSeries[] => {
		const entry = charts[index];
		if (entry === undefined) return [];
		const lines = chartQueries(entry.chart, entry.group).flatMap((query, q) => {
			const data = requests.flatMap((r, i) =>
				r.index === index && r.q === q ? [{ scope: r.scope, series: results[i]?.data ?? [] }] : [],
			);
			return namedSeries(data, query.split, clusterNames).map(({ key, name, series }) => ({
				key: `${String(q)}/${key}`,
				name: query.ceiling === null ? name : `${name} · ${query.ceiling}`,
				series,
				dashed: query.ceiling !== null,
			}));
		});
		return lines.map(({ key, name, series, dashed }) => ({
			key,
			name,
			color: seriesColor(lineColor(key)),
			dashed,
			limits: [],
			points: series.points.flatMap((p) => {
				const t = maybeTsMs(p.timestamp);
				return t === undefined ? [] : [{ t, v: p.value * (entry.chart.scale ?? 1) }];
			}),
		}));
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
			{groups.length === 0 && <p className="m-0 text-fg3">No component matches these filters.</p>}
			{groups.map((group) => (
				<Section key={group.key} title={group.title} card={false}>
					<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
						{charts.flatMap((c, index) => (c.group === group ? [card(c.chart, index)] : []))}
					</div>
					{group.key === "stores" && <OrgTelemetryStorage />}
				</Section>
			))}
			{groups.some((g) => g.component === null) && (
				<TelemetryPipeline
					scopes={scoped}
					spanMs={spanMs}
					endMs={endMs}
					from={from}
					to={to}
					clusterNames={clusterNames}
					clusterRegions={new Map((clusters.data?.clusters ?? []).map((c) => [c.id, c.region]))}
					actions={actions}
				/>
			)}
		</>
	);
}
