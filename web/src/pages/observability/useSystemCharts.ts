import { useTransport } from "@connectrpc/connect-query";

import { useNow } from "@/hooks/useNow";
import { useMetricQueries } from "@/hooks/useQueryMetrics";
import { maybeTsMs } from "@/lib/time";

import { useSeriesColors } from "./series-color";
import type { ChartSeries } from "./MetricChart";
import {
	chartQueries,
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

/** Reads each chart's metric and ceiling, and names and colours its lines. */
export function useSystemCharts(
	charts: SystemChartEntry[],
	scope: SystemScope,
	spanMs: number,
	endMs: number | undefined,
	clusterNames: ReadonlyMap<string, string>,
) {
	const transport = useTransport();
	const now = useNow(60_000).getTime();
	const requests = charts.flatMap(({ group, chart }, index) =>
		chartQueries(chart, group).map((query, q) => ({ index, q, group, query })),
	);
	const results = useMetricQueries(
		transport,
		requests.map(({ group, query }) => ({
			workspaceId: "",
			installation: true,
			environmentId: "",
			resourceIds: [],
			spanMs,
			endMs,
			metricName: query.metric,
			aggregation: query.aggregation,
			query: scope.query,
			byRegion: scope.byRegion,
			attributes: group.component === null ? scope.attributes : { component: group.component, ...scope.attributes },
			attributeIn: query.attributeIn,
			groupBy: query.split,
			topGroups: TOP_GROUPS,
		})),
		now,
	);
	const resultsOf = (index: number) => results.filter((_, i) => requests[i]?.index === index);
	const linesOf = (index: number) => {
		const entry = charts[index];
		if (entry === undefined) return [];
		return chartQueries(entry.chart, entry.group).flatMap((query, q) => {
			const data = results[requests.findIndex((r) => r.index === index && r.q === q)]?.data ?? [];
			return namedSeries(data, scope, query.split, clusterNames).map(({ key, name, series }) => ({
				key: `${String(q)}/${key}`,
				name: query.ceiling === null ? name : `${name} · ${query.ceiling}`,
				series,
				dashed: query.ceiling !== null,
				dash: query.ceiling === "Requested" ? "3 3" : "8 4",
			}));
		});
	};
	const colors = useSeriesColors(charts.flatMap((_, index) => linesOf(index).map((line) => line.key)));
	const seriesOf = (index: number): ChartSeries[] => {
		const entry = charts[index];
		if (entry === undefined) return [];
		return linesOf(index).map(({ key, name, series, dashed, dash }) => ({
			key,
			name,
			color: colors.get(key)!,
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
