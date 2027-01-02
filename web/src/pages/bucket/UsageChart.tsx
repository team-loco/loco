import { Bar, CartesianGrid, ComposedChart, Line, XAxis, YAxis } from "recharts";

import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { isolatedDots } from "@/lib/chart-dot";
import { formatDateTime, formatHourMinute, formatMonthDay, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { type UsageRange, type UsageRow, axisIndexes, chartScale } from "./bucket-metrics";

const PLOT_HEIGHT = 170;
const X_AXIS_HEIGHT = 24;
const TICK_CHAR_PX = 6.5;
const TICK_PAD_PX = 20;
const AXIS_TICK = { fontSize: 10.5, fill: "var(--fg4)", fontFamily: "var(--font-mono)" };

type SeriesKey = Exclude<keyof UsageRow, "time">;

export interface ChartSeries {
	key: SeriesKey;
	label: string;
	color: string;
}

function UsageTooltip({
	active,
	payload,
	series,
	format,
	pref,
}: {
	active?: boolean;
	payload?: { payload: UsageRow }[];
	series: readonly ChartSeries[];
	format: (value: number) => string;
	pref: TimePreferences;
}) {
	const row = payload?.[0]?.payload;
	if (active !== true || row === undefined) return null;
	return (
		<div className="flex min-w-32 flex-col gap-1.5 rounded-lg border border-line bg-background px-2.5 py-2 text-[12px] shadow-popover">
			<span className="font-medium">{formatDateTime(row.time, false, false, pref)}</span>
			{series.map((s) => {
				const value = row[s.key];
				return (
					<span key={s.key} className="flex items-center gap-2">
						<i aria-hidden className="size-2 rounded-[2px]" style={{ backgroundColor: s.color }} />
						<span className="text-fg2">{s.label}</span>
						<span className="ml-auto pl-3 font-mono">{value === undefined ? "—" : format(value)}</span>
					</span>
				);
			})}
		</div>
	);
}

/** Stacked bars or lines of the usage rows, with a legend, three gridlines and four time labels. */
export function UsageChart({
	title,
	rows,
	series,
	kind,
	range,
	format,
	className,
}: {
	title: string;
	rows: readonly UsageRow[];
	series: readonly ChartSeries[];
	kind: "bars" | "lines";
	range: UsageRange;
	format: (value: number) => string;
	className?: string;
}) {
	const pref = useTimePreferences();
	const values = (row: UsageRow) => series.map((s) => row[s.key] ?? 0);
	const peak = Math.max(
		0,
		...rows.map((row) => (kind === "bars" ? values(row).reduce((a, b) => a + b, 0) : Math.max(0, ...values(row)))),
	);
	const scale = chartScale(peak);
	const labelWidth = Math.max(...scale.ticks.map((tick) => format(tick).length)) * TICK_CHAR_PX + TICK_PAD_PX;
	const labelTimes = axisIndexes(rows.length).flatMap((i) => rows[i]?.time ?? []);
	const label = (time: number) => (range === "24h" ? formatHourMinute(time, pref) : formatMonthDay(time, pref));
	return (
		<div
			data-slot="usage-chart"
			role="group"
			aria-label={`${title}, last ${range}`}
			className={cn("flex min-w-0 flex-col gap-2.5 rounded-card bg-panel px-5 pt-4 pb-3", className)}
		>
			<div className="flex flex-wrap items-center gap-x-4 gap-y-1">
				<h3 className="m-0 text-[13.5px] font-medium">{title}</h3>
				<div className="ml-auto flex items-center gap-3.5 text-[12.5px] text-fg2">
					{series.map((s) => (
						<span key={s.key} className="inline-flex items-center gap-1.5">
							<i aria-hidden className="size-2.5 rounded-[2px]" style={{ backgroundColor: s.color }} />
							{s.label}
						</span>
					))}
				</div>
			</div>
			<ChartContainer
				config={Object.fromEntries(series.map((s) => [s.key, { label: s.label, color: s.color }]))}
				className="aspect-auto w-full"
				style={{ height: PLOT_HEIGHT + X_AXIS_HEIGHT }}
			>
				<ComposedChart data={[...rows]} margin={{ top: 8, right: 18, bottom: 0, left: 0 }} barCategoryGap="20%">
					<CartesianGrid vertical={false} stroke="var(--line)" strokeDasharray="3 3" />
					<XAxis
						dataKey="time"
						ticks={labelTimes}
						tickFormatter={label}
						interval={0}
						tickLine={false}
						height={X_AXIS_HEIGHT}
						axisLine={{ stroke: "var(--line2)" }}
						tick={AXIS_TICK}
					/>
					<YAxis
						domain={[0, scale.top]}
						ticks={scale.ticks}
						tickFormatter={format}
						tickLine={false}
						axisLine={false}
						width={labelWidth}
						tick={AXIS_TICK}
					/>
					<ChartTooltip
						cursor={kind === "bars" ? { fill: "var(--fg)", fillOpacity: 0.07 } : { stroke: "var(--line2)" }}
						content={<UsageTooltip series={series} format={format} pref={pref} />}
					/>
					{kind === "bars"
						? series.map((s) => (
								<Bar key={s.key} dataKey={s.key} stackId="usage" fill={s.color} isAnimationActive={false} />
							))
						: series.map((s) => (
								<Line
									key={s.key}
									dataKey={s.key}
									stroke={s.color}
									strokeWidth={1.75}
									dot={isolatedDots(
										rows.map((row) => row[s.key]),
										s.color,
									)}
									isAnimationActive={false}
								/>
							))}
				</ComposedChart>
			</ChartContainer>
		</div>
	);
}
