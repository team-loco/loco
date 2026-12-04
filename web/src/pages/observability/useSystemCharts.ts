import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";

import { useNow } from "@/hooks/useNow";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { maybeTsMs } from "@/lib/time";

import { seriesColor } from "./context";
import type { ChartSeries } from "./MetricChart";
import {
	chartQueries,
	lineColor,
	namedSeries,
	TOP_GROUPS,
	type SystemChart,
	type SystemGroup,
	type SystemScope,
} from "./system-metrics";

export interface SystemChartEntry {
	group: SystemGroup;
	chart: SystemChart;
	key: string;
}

/** Reads each chart's metric and ceiling in every scope, and names and colours its lines. */
export function useSystemCharts(
	charts: SystemChartEntry[],
	scoped: SystemScope[],
	spanMs: number,
	endMs: number | undefined,
	clusterNames: ReadonlyMap<string, string>,
) {
	const transport = useTransport();
	const now = useNow(60_000).getTime();
	const queryEnd = endMs ?? now;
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
				endMs: queryEnd,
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
				dash: query.ceiling === "Requested" ? "3 3" : "8 4",
			}));
		});
		return lines.map(({ key, name, series, dashed, dash }) => ({
			key,
			name,
			color: seriesColor(lineColor(key)),
			dashed,
			dash: dashed ? dash : "",
			limits: [],
			points: series.points.flatMap((p) => {
				const t = maybeTsMs(p.timestamp);
				return t === undefined ? [] : [{ t, v: p.value * (entry.chart.scale ?? 1) }];
			}),
		}));
	};
	return { results, resultsOf, seriesOf };
}
