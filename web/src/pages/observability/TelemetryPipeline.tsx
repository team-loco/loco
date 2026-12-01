import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";

import { Section } from "@/components/design/Page";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";

import { seriesColor } from "./context";
import type { PinAction } from "./MetricChart";
import { clusterName, lineColor, type SystemScope } from "./system-metrics";
import { SystemChartCard } from "./SystemChartCard";
import { TelemetryFreshness } from "./TelemetryFreshness";
import { chartQueries, PIPELINE_CHARTS, pipelineLines, type PipelineChart } from "./telemetry-pipeline";

interface PipelineWindow {
	scopes: SystemScope[];
	spanMs: number;
	endMs: number | undefined;
	from: number;
	to: number;
	clusterNames: ReadonlyMap<string, string>;
	actions: (t: number) => PinAction[];
}

/** One telemetry pipeline chart, one line per cluster. */
export function PipelineChartCard({
	chart,
	scopes,
	spanMs,
	endMs,
	from,
	to,
	clusterNames,
	actions,
}: PipelineWindow & { chart: PipelineChart }) {
	const transport = useTransport();
	const plan = chartQueries(chart).flatMap((read, query) => scopes.map((scope) => ({ query, read, scope })));
	const results = useQueries({
		queries: plan.map(({ read, scope }) =>
			metricsQueryOptions(transport, {
				workspaceId: "",
				installation: true,
				environmentId: "",
				resourceIds: [],
				spanMs,
				endMs,
				metricName: read.metric,
				aggregation: chart.aggregation,
				regions: scope.regions,
				byRegion: scope.byRegion,
				attributes: scope.attributes,
				groupBy: read.group,
				topGroups: read.top,
			}),
		),
	});
	const lists = chartQueries(chart).map((_, query) =>
		plan.flatMap((p, i) => (p.query === query ? [results[i]?.data ?? []] : [])),
	);
	const series = pipelineLines(chart, lists, scopes, clusterNames).map((line) => ({
		...line,
		color: seriesColor(lineColor(line.name)),
		dashed: false,
		limits: [],
	}));
	return (
		<SystemChartCard
			title={chart.title}
			noun={chart.noun}
			unit={chart.unit}
			format={chart.format}
			series={series}
			results={results}
			from={from}
			to={to}
			actions={actions}
		/>
	);
}

/** The collectors' queues and failures and the observability proxy's ingest, one line per cluster. */
export function TelemetryPipeline({
	clusterRegions,
	...window
}: PipelineWindow & { clusterRegions: ReadonlyMap<string, string> }) {
	const { scopes, clusterNames } = window;
	const named = scopes.flatMap((scope) =>
		scope.attributes["cluster"] === undefined ? [] : [scope.attributes["cluster"]],
	);
	const regions = scopes.some((scope) => scope.byRegion) ? scopes.flatMap((scope) => scope.regions) : null;
	/** Whether the page's @cluster and @region terms keep a cluster; the control plane's region is not listed. */
	const kept = (id: string) => {
		if (scopes.length === 0) return false;
		const inRegion = regions === null || regions.includes(clusterRegions.get(id) ?? "");
		return (named.length === 0 || named.includes(id)) && inRegion;
	};
	return (
		<Section title="Telemetry pipeline" card={false}>
			<div className="flex flex-col gap-3">
				<p className="m-0 text-[13px] text-fg3">
					Ingest charts come from the observability proxy, so @region terms keep them only in the control plane&apos;s
					region.
				</p>
				<TelemetryFreshness keep={kept} nameOf={(id) => clusterName(id, clusterNames)} />
				<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
					{PIPELINE_CHARTS.map((chart) => (
						<PipelineChartCard key={chart.key} chart={chart} {...window} />
					))}
				</div>
			</div>
		</Section>
	);
}
