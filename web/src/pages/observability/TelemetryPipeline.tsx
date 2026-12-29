import { useTransport } from "@connectrpc/connect-query";
import { useQueries, type UseQueryResult } from "@tanstack/react-query";
import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import type { ReactNode } from "react";

import { Section } from "@/components/design/Page";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";

import { useSeriesColors } from "./series-color";
import type { ChartSeries, PinAction } from "./MetricChart";
import type { SystemScope } from "./system-metrics";
import { SystemChartCard } from "./SystemChartCard";
import { chartQueries, pipelineLines, type PipelineChart } from "./telemetry-pipeline";

interface PipelineWindow {
	from: number;
	to: number;
	actions: (t: number) => PinAction[];
}

/** One telemetry pipeline chart's results and its lines, one per cluster. */
export interface PipelineEntry {
	chart: PipelineChart;
	results: UseQueryResult<MetricSeries[]>[];
	series: ChartSeries[];
}

/** Reads the telemetry pipeline charts and names and colours their lines. */
export function usePipelineCharts(
	charts: PipelineChart[],
	scope: SystemScope,
	spanMs: number,
	endMs: number | undefined,
	clusterNames: ReadonlyMap<string, string>,
): PipelineEntry[] {
	const transport = useTransport();
	const plan = charts.flatMap((chart) => chartQueries(chart).map((read) => ({ chart, read })));
	const results = useQueries({
		queries: plan.map(({ chart, read }) =>
			metricsQueryOptions(transport, {
				workspaceId: "",
				installation: true,
				environmentId: "",
				resourceIds: [],
				spanMs,
				endMs,
				metricName: read.metric,
				aggregation: chart.aggregation,
				byRegion: scope.byRegion,
				attributes: scope.attributes,
				query: scope.query,
				groupBy: read.group,
				topGroups: read.top,
			}),
		),
	});
	const owned = charts.map((chart) => {
		const own = results.filter((_, i) => plan[i]?.chart === chart);
		const lines = pipelineLines(
			chart,
			own.map((result) => result.data ?? []),
			scope,
			clusterNames,
		);
		return { chart, own, lines };
	});
	const colors = useSeriesColors(owned.flatMap(({ lines }) => lines.map((line) => line.key)));
	return owned.map(({ chart, own, lines }) => ({
		chart,
		results: own,
		series: lines.map((line) => ({
			...line,
			color: colors.get(line.key)!,
			dashed: false,
			limits: [],
		})),
	}));
}

export function PipelineChartCard({ entry, ...window }: PipelineWindow & { entry: PipelineEntry }) {
	const { chart, results, series } = entry;
	return (
		<SystemChartCard
			title={chart.title}
			noun={chart.noun}
			unit={chart.unit}
			format={chart.format}
			series={series}
			results={results}
			{...window}
		/>
	);
}

/** The collectors' queues and failures and the observability proxy's ingest, one line per cluster. */
export function TelemetryPipeline({
	entries,
	freshness,
	...window
}: PipelineWindow & { entries: PipelineEntry[]; freshness: ReactNode }) {
	return (
		<Section title="Telemetry pipeline" card={false}>
			<div className="flex flex-col gap-3">
				<p className="m-0 text-[13px] text-fg3">
					Ingest charts come from the observability proxy, so region terms keep them only in the control plane&apos;s
					region.
				</p>
				{freshness}
				<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
					{entries.map((entry) => (
						<PipelineChartCard key={entry.chart.key} entry={entry} {...window} />
					))}
				</div>
			</div>
		</Section>
	);
}
