import type { ReactNode } from "react";
import { Skeleton } from "@/components/design/Skeleton";
import { Unavailable } from "@/components/design/Unavailable";
import { MetricChart, type ChartMarker, type ChartSeries, type PinAction } from "./MetricChart";
const CHART_HEIGHT = 220;
export function MetricCard({
	title,
	series,
	loading,
	failed,
	from,
	to,
	unit,
	format,
	actions,
	markers,
	controls,
	filter,
	total = false,
}: {
	title: string;
	series: ChartSeries[];
	loading: boolean;
	/** The read failed; the section's banner says so and the card draws empty. */
	failed: boolean;
	from: number;
	to: number;
	unit: string;
	format: (v: number) => string;
	actions: (t: number) => PinAction[];
	markers: ChartMarker[];
	controls?: ReactNode;
	filter?: ReactNode;
	/** The series are counts per bucket: the headline is their sum over the range, across every series, not the latest bucket. */
	total?: boolean;
}) {
	const multiRegion = new Set(series.map((s) => s.group)).size > 1;
	const headline = () => {
		if (total) {
			const points = series.flatMap((entry) => entry.points);
			return points.length === 0 ? "—" : format(points.reduce((sum, point) => sum + point.v, 0));
		}
		const point = series[0]!.points.at(-1);
		return point === undefined ? "—" : format(point.v);
	};
	const showsHeadline = series.length === 1 || total;
	let content: ReactNode;
	if (failed) content = <div style={{ height: CHART_HEIGHT }} />;
	else if (loading) content = <Skeleton style={{ height: CHART_HEIGHT }} />;
	else if (!series.some((entry) => entry.points.length > 0))
		content = (
			<div className="flex items-center justify-center text-[12px] text-fg3" style={{ height: CHART_HEIGHT }}>
				No data in this range
			</div>
		);
	else
		content = (
			<MetricChart
				title={title}
				series={series}
				from={from}
				to={to}
				fmt={format}
				highlight={null}
				unit={unit}
				height={CHART_HEIGHT}
				markers={markers}
				actions={actions}
			/>
		);
	return (
		<section aria-label={title} className="flex min-w-0 flex-col gap-2 rounded-card bg-panel px-5 pt-4 pb-3.5">
			<div className="flex flex-wrap items-center justify-between gap-2">
				<h3 className="m-0 text-[14px] font-medium">{title}</h3>
				{controls}
			</div>
			{showsHeadline && (
				<div className="font-mono text-[23px] leading-tight tracking-tight tabular-nums">
					{failed ? <Unavailable what={title.toLowerCase()} /> : headline()}
				</div>
			)}
			{filter}
			{content}
			<ul className="m-0 flex max-h-32 list-none flex-wrap gap-x-4 gap-y-1 overflow-y-auto p-0 text-[11px] text-fg3">
				{series.map((s) => (
					<li key={s.key} className="flex min-w-0 items-center gap-1.5">
						<svg width="14" height="4" className="shrink-0" aria-hidden="true">
							<line x1="0" x2="14" y1="2" y2="2" stroke={s.color} strokeWidth="2" strokeDasharray={s.dash} />
						</svg>
						<span className="break-all">{s.name}</span>
						{multiRegion && s.group !== undefined && (
							<span className="rounded-sm border border-line2 px-1 font-mono text-[10.5px] text-fg3">{s.group}</span>
						)}
					</li>
				))}
			</ul>
		</section>
	);
}
