import { Bar, BarChart, ReferenceArea, XAxis, YAxis } from "recharts";

import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { formatHourMinute, formatDateTime, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { type ActivityBar, type BarSeries, HALF_HOUR_MS, barHeights, barTotal, windowLabels } from "./activity-rows";

const PLOT_HEIGHT = 56;

/** The time a bar covers: hours and minutes within a day, with the day beyond it. */
export function barLabel(startMs: number, bucketMs: number, pref: TimePreferences): string {
	if (bucketMs >= 3_600_000) return formatDateTime(startMs, false, false, pref);
	return `${formatHourMinute(startMs, pref)}–${formatHourMinute(startMs + bucketMs, pref)}`;
}

function ActivityTooltip({
	active,
	payload,
	pref,
	series,
	bucketMs,
	noun,
}: {
	active?: boolean;
	payload?: { payload: ActivityBar }[];
	pref: TimePreferences;
	series: readonly BarSeries[];
	bucketMs: number;
	noun: string;
}) {
	const bar = payload?.[0]?.payload;
	if (active !== true || bar === undefined) return null;
	const present = series.toReversed().filter((s) => (bar.counts[s.key] ?? 0) > 0);
	return (
		<div
			data-bar-start={bar.startMs}
			className="flex flex-col gap-1 rounded-md border border-line2 bg-raise px-2.5 py-2 text-[12px] shadow-md"
		>
			<span className="font-mono text-fg3">{barLabel(bar.startMs, bucketMs, pref)}</span>
			{present.length === 0 && <span className="text-fg2">No {noun}</span>}
			{present.map((s) => (
				<span key={s.key} className="flex items-center gap-1.5">
					<i aria-hidden className="size-2.5 rounded-[2px]" style={{ backgroundColor: s.color }} />
					{s.label}
					<span className="ml-auto pl-3 font-mono">{bar.counts[s.key]}</span>
				</span>
			))}
		</div>
	);
}

/** Events per bucket of time by series; a click picks a bucket, a second click drops it. */
export function ActivityChart({
	bars,
	series,
	bucketMs,
	spanMs,
	noun,
	selected,
	onSelect,
}: {
	bars: ActivityBar[];
	/** The slices of each bar from the bottom. */
	series: readonly BarSeries[];
	bucketMs: number;
	/** The time the chart covers, for its labels. */
	spanMs: number;
	/** What the bars count, as a plural. */
	noun: string;
	/** Where the picked bucket starts; null when none is. */
	selected: number | null;
	onSelect: (startMs: number | null) => void;
}) {
	const pref = useTimePreferences();
	const pick = (bar: ActivityBar | undefined) => {
		if (bar === undefined) return;
		if (bar.startMs === selected) onSelect(null);
		else if (barTotal(bar) > 0) onSelect(bar.startMs);
	};
	const [first, middle, last] = windowLabels(spanMs);
	return (
		<div className="px-3 pt-3">
			<ChartContainer
				config={{}}
				role="group"
				aria-label={`${noun[0]!.toUpperCase()}${noun.slice(1)} per ${bucketMs === HALF_HOUR_MS ? "half hour" : "period"}`}
				className="aspect-auto w-full [&_.recharts-rectangle.recharts-tooltip-cursor]:fill-foreground/10 [&_.recharts-wrapper]:cursor-pointer"
				style={{ height: PLOT_HEIGHT }}
				onKeyDown={(event) => {
					if (event.key !== "Enter") return;
					// The arrow keys move the tooltip, which names its bucket.
					const shown = event.currentTarget.querySelector<HTMLElement>("[data-bar-start]")?.dataset["barStart"];
					pick(bars.find((bar) => bar.startMs === Number(shown)));
				}}
			>
				<BarChart
					data={bars}
					margin={{ top: 2, right: 0, bottom: 0, left: 0 }}
					barCategoryGap={2}
					onClick={(state) => {
						pick(bars[Number(state.activeTooltipIndex)]);
					}}
				>
					<XAxis dataKey="startMs" hide />
					<YAxis hide domain={[0, "dataMax"]} />
					{selected !== null && <ReferenceArea x1={selected} x2={selected} fill="var(--fg)" fillOpacity={0.09} />}
					<ChartTooltip content={<ActivityTooltip pref={pref} series={series} bucketMs={bucketMs} noun={noun} />} />
					{/* The first bar is the bottom of the stack. */}
					{series.map((s) => (
						<Bar
							key={s.key}
							dataKey={(bar: ActivityBar) => barHeights(bar)[s.key] ?? 0}
							stackId="activity"
							fill={s.color}
							minPointSize={(_, index) => ((bars[index]?.counts[s.key] ?? 0) > 0 ? 2 : 0)}
							isAnimationActive={false}
						/>
					))}
				</BarChart>
			</ChartContainer>
			<div aria-hidden className="flex justify-between font-mono text-[11px] text-fg4">
				<span>{first}</span>
				<span>{middle}</span>
				<span>{last}</span>
			</div>
		</div>
	);
}
