import { useTransport } from "@connectrpc/connect-query";
import { MetricGroup } from "@gen/loco/observability/v1/observability_pb";
import { useQueries } from "@tanstack/react-query";

import { Section } from "@/components/design/Page";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";

import { seriesColor } from "./context";
import type { PinAction } from "./MetricChart";
import type { SystemScope } from "./system-metrics";
import { SystemChartCard } from "./SystemChartCard";
import { chartQueries, PIPELINE_CHARTS, pipelineLines, type PipelineChart } from "./telemetry-pipeline";

/** The collectors' queues and failures and the observability proxy's ingest, one line per cluster. */
export function TelemetryPipeline({
	scopes,
	spanMs,
	endMs,
	from,
	to,
	clusterNames,
	actions,
}: {
	scopes: SystemScope[];
	spanMs: number;
	endMs: number | undefined;
	from: number;
	to: number;
	clusterNames: ReadonlyMap<string, string>;
	actions: (t: number) => PinAction[];
}) {
	const transport = useTransport();
	const plan = PIPELINE_CHARTS.flatMap((chart, index) =>
		chartQueries(chart).flatMap(({ metric, top }, query) =>
			scopes.map((scope) => ({ chart, index, query, metric, top, scope })),
		),
	);
	const results = useQueries({
		queries: plan.map(({ chart, metric, top, scope }) =>
			metricsQueryOptions(transport, {
				workspaceId: "",
				installation: true,
				environmentId: "",
				resourceIds: [],
				spanMs,
				endMs,
				metricName: metric,
				aggregation: chart.aggregation,
				regions: scope.regions,
				attributes: { ...chart.attributes, ...scope.attributes },
				groupBy: MetricGroup.CLUSTER,
				topGroups: top,
			}),
		),
	});
	const card = (chart: PipelineChart, index: number) => {
		const planned = plan.flatMap((p, i) => (p.index === index ? [{ ...p, result: results[i] }] : []));
		const chartResults = planned.flatMap((p) => (p.result === undefined ? [] : [p.result]));
		const lists = chartQueries(chart).map((_, query) =>
			planned.flatMap((p) => (p.query === query ? [p.result?.data ?? []] : [])),
		);
		const series = pipelineLines(chart, lists, clusterNames).map((line, i) => ({
			...line,
			color: seriesColor(i),
			dashed: false,
			limits: [],
		}));
		return (
			<SystemChartCard
				key={chart.key}
				title={chart.title}
				noun={chart.noun}
				unit={chart.unit}
				format={chart.format}
				series={series}
				results={chartResults}
				from={from}
				to={to}
				actions={actions}
			/>
		);
	};
	return (
		<Section title="Telemetry pipeline" card={false}>
			<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">{PIPELINE_CHARTS.map(card)}</div>
		</Section>
	);
}
