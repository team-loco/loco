import { useTimePreferences } from "@/lib/useTimePreferences";
import { useQuery, useTransport } from "@connectrpc/connect-query";
import { listClusters } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { useQueries } from "@tanstack/react-query";
import { queryMetrics } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { ScrollTextIcon, WaypointsIcon } from "lucide-react";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { isUnimplemented } from "@/lib/error-handler";
import { aroundWindow, resolveWindow, windowSpan } from "@/lib/obs-time";
import { maybeTsMs, formatHourMinute } from "@/lib/time";

import { seriesColor, useObs, useObsNow } from "./context";
import { MetricChart, type ChartSeries, type PinAction } from "./MetricChart";
import { ObsHero } from "./ObsEmpty";
import { QueryBar, type ValueCounts } from "./QueryBar";
import {
	lineColor,
	namedSeries,
	scopes,
	SYSTEM_GROUPS,
	TOP_GROUPS,
	visibleGroups,
	type SystemChart,
} from "./system-metrics";
import { ViewHeader } from "./ViewHeader";

const NOW_TICK_MS = 60_000;
const CHART_HEIGHT = 190;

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
			return SYSTEM_GROUPS.flatMap((g) => (g.component === null ? [] : [[g.component, 0]]));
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
	const results = useQueries({
		queries: charts.flatMap(({ group, chart }) =>
			scoped.map((scope) =>
				metricsQueryOptions(transport, {
					workspaceId: "",
					installation: true,
					environmentId: "",
					resourceIds: [],
					spanMs,
					endMs,
					metricName: chart.metric,
					aggregation: chart.aggregation,
					regions: scope.regions,
					byRegion: scope.byRegion,
					attributes: group.component === null ? scope.attributes : { component: group.component, ...scope.attributes },
					groupBy: group.split,
					topGroups: TOP_GROUPS,
				}),
			),
		),
	});
	const resultsOf = (index: number) => results.slice(index * scoped.length, (index + 1) * scoped.length);
	const seriesOf = (index: number): ChartSeries[] => {
		const entry = charts[index];
		if (entry === undefined) return [];
		const data = scoped.map((scope, i) => ({ scope, series: resultsOf(index)[i]?.data ?? [] }));
		return namedSeries(data, entry.group.split, clusterNames).map(({ name, series }) => ({
			key: name,
			name,
			color: seriesColor(lineColor(name)),
			dashed: false,
			limits: [],
			points: series.points.flatMap((p) => {
				const t = maybeTsMs(p.timestamp);
				return t === undefined ? [] : [{ t, v: p.value }];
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

	const card = (chart: SystemChart, index: number) => {
		const series = seriesOf(index);
		const chartResults = resultsOf(index);
		const failed = chartResults.find((r) => r.error !== null && !r.isFetching)?.error ?? null;
		const loading = failed === null && chartResults.some((r) => r.isLoading);
		return (
			<section
				key={charts[index]?.key}
				aria-label={chart.title}
				className="flex min-w-0 flex-col gap-3.5 rounded-card bg-panel px-5 pt-[18px] pb-4"
			>
				<div className="flex items-baseline gap-2">
					<h3 className="m-0 text-[15px] font-medium tracking-[-0.01em]">{chart.title}</h3>
					<span className="font-mono text-[12px] text-fg3">{chart.noun}</span>
				</div>
				{failed !== null ? (
					<ErrorState
						error={failed}
						what={chart.title}
						rpc={queryMetrics}
						onRetry={async () => await Promise.all(chartResults.map(async (r) => await r.refetch()))}
					/>
				) : loading ? (
					<Skeleton className="w-full" style={{ height: CHART_HEIGHT }} />
				) : series.every((s) => s.points.length === 0) ? (
					<div
						className="flex items-center justify-center rounded-lg border border-dashed border-line2 text-sm text-fg3"
						style={{ height: CHART_HEIGHT }}
					>
						No data in this range
					</div>
				) : (
					<MetricChart
						title={chart.title}
						series={series}
						from={from}
						to={to}
						fmt={chart.format}
						unit={chart.unit}
						highlight={null}
						markers={[]}
						height={CHART_HEIGHT}
						actions={actions}
					/>
				)}
			</section>
		);
	};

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
				</Section>
			))}
		</>
	);
}
