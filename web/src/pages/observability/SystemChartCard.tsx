import { retrying, useHeldError } from "@/hooks/useHeldError";
import { queryMetrics } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import type { UseQueryResult } from "@tanstack/react-query";

import { ErrorState } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";

import { MetricChart, type ChartSeries, type PinAction } from "./MetricChart";

const CHART_HEIGHT = 190;

/** One chart of the System metrics page, with its loading, empty and error states. */
export function SystemChartCard({
	title,
	noun,
	unit,
	format,
	series,
	results,
	from,
	to,
	actions,
}: {
	title: string;
	noun: string;
	unit: string;
	format: (value: number) => string;
	series: ChartSeries[];
	results: UseQueryResult[];
	from: number;
	to: number;
	actions: (t: number) => PinAction[];
}) {
	const failed = useHeldError(
		results.find((r) => r.error !== null)?.error ?? null,
		results.some((r) => retrying(r)),
	);
	const loading = failed === null && results.some((r) => r.isLoading);
	return (
		<section aria-label={title} className="flex min-w-0 flex-col gap-3.5 rounded-card bg-panel px-5 pt-[18px] pb-4">
			<div className="flex items-baseline gap-2">
				<h3 className="m-0 text-[15px] font-medium tracking-[-0.01em]">{title}</h3>
				<span className="font-mono text-[12px] text-fg3">{noun}</span>
			</div>
			{failed !== null ? (
				<ErrorState
					error={failed}
					what={title}
					rpc={queryMetrics}
					onRetry={async () => await Promise.all(results.map(async (r) => await r.refetch()))}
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
					title={title}
					series={series}
					from={from}
					to={to}
					fmt={format}
					unit={unit}
					highlight={null}
					markers={[]}
					height={CHART_HEIGHT}
					actions={actions}
				/>
			)}
		</section>
	);
}
