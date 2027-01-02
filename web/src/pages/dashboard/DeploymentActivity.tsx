import { Bar, BarChart, ReferenceArea, XAxis, YAxis } from "recharts";

import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { formatHourMinute, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { type ActivityBar, DEPLOYMENT_STATES, HALF_HOUR_MS, barHeight } from "./deployment-rows";

const PLOT_HEIGHT = 56;

export function halfHourLabel(startMs: number, pref: TimePreferences): string {
	return `${formatHourMinute(startMs, pref)}–${formatHourMinute(startMs + HALF_HOUR_MS, pref)}`;
}

function ActivityTooltip({
	active,
	payload,
	filtered,
	pref,
}: {
	active?: boolean;
	payload?: { payload: ActivityBar }[];
	filtered: boolean;
	pref: TimePreferences;
}) {
	const bar = payload?.[0]?.payload;
	if (active !== true || bar === undefined) return null;
	const present = DEPLOYMENT_STATES.filter((s) => bar.counts.has(s.value));
	return (
		<div
			data-bar-start={bar.startMs}
			className="flex flex-col gap-1 rounded-md border border-line2 bg-raise px-2.5 py-2 text-[12px] shadow-md"
		>
			<span className="font-mono text-fg3">{halfHourLabel(bar.startMs, pref)}</span>
			{present.length === 0 && (
				<span className="text-fg2">{filtered ? "No deployments with this status" : "No deployments"}</span>
			)}
			{present.map((s) => (
				<span key={s.value} className="flex items-center gap-1.5">
					<i aria-hidden className="size-2.5 rounded-[2px]" style={{ backgroundColor: s.color }} />
					{s.label}
					<span className="ml-auto pl-3 font-mono">{bar.counts.get(s.value)}</span>
				</span>
			))}
		</div>
	);
}

/** Deployments per half hour by status; a click picks a half hour, a second click drops it. */
export function DeploymentActivity({
	bars,
	filtered,
	selected,
	onSelect,
}: {
	bars: ActivityBar[];
	/** Whether the bars count only some statuses. */
	filtered: boolean;
	/** Where the picked half hour starts; null when none is. */
	selected: number | null;
	onSelect: (startMs: number | null) => void;
}) {
	const pref = useTimePreferences();
	const pick = (bar: ActivityBar | undefined) => {
		if (bar === undefined) return;
		if (bar.startMs === selected) onSelect(null);
		else if (bar.counts.size > 0) onSelect(bar.startMs);
	};
	return (
		<div className="px-3 pt-3">
			<ChartContainer
				config={{}}
				role="group"
				aria-label="Deployments per half hour"
				className="aspect-auto w-full [&_.recharts-rectangle.recharts-tooltip-cursor]:fill-foreground/10 [&_.recharts-wrapper]:cursor-pointer"
				style={{ height: PLOT_HEIGHT }}
				onKeyDown={(event) => {
					if (event.key !== "Enter") return;
					// The arrow keys move the tooltip, which names its half hour.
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
					{/* Above the table's pinned header, which the tooltip hangs over. */}
					<ChartTooltip content={<ActivityTooltip filtered={filtered} pref={pref} />} wrapperStyle={{ zIndex: 10 }} />
					{/* The first bar is the bottom of the stack. */}
					{DEPLOYMENT_STATES.toReversed().map((s) => (
						<Bar
							key={s.value}
							dataKey={(bar: ActivityBar) => barHeight(bar, s.value)}
							stackId="deployments"
							fill={s.color}
							minPointSize={(_, index) => (bars[index]?.counts.has(s.value) === true ? 2 : 0)}
							isAnimationActive={false}
						/>
					))}
				</BarChart>
			</ChartContainer>
			<div aria-hidden className="flex justify-between font-mono text-[11px] text-fg4">
				<span>24h ago</span>
				<span>12h ago</span>
				<span>now</span>
			</div>
		</div>
	);
}
