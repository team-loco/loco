import type { ComponentProps } from "react";
import { Bar, BarChart, CartesianGrid, Rectangle, ReferenceArea, XAxis, YAxis } from "recharts";
import type { ConnectError } from "@connectrpc/connect";
import { queryJobActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { JobActivity } from "@gen/loco/resource/v1/resource_pb";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { type TimePreferences, formatDateTime, formatDuration, formatHourMinute, formatMonthDay } from "@/lib/time";
import { useJobTimePreferences } from "./useJobTime";
import { cn } from "@/lib/utils";

import {
	BUCKETS,
	type ChartSlot,
	MARK_CLASS,
	MARK_LABEL,
	type MarkKind,
	RANGES,
	type RangeValue,
	type RunMark,
	axisLabel,
	bucketMarks,
	chartSlots,
	countNotes,
	durationAxis,
	durationNote,
	runStats,
	timeTicks,
	totalRuns,
} from "./chart";

const PLOT_HEIGHT = 170;
const X_AXIS_HEIGHT = 24;
const MIN_BAR_PX = 3;
const AXIS_TICK = { fontSize: 10.5, fill: "var(--fg4)", fontFamily: "var(--font-mono)" };

const LEGEND_ORDER: MarkKind[] = ["ok", "retry", "fail", "missed", "stopped", "active"];

function markTip(mark: RunMark, pref: TimePreferences): string {
	const when = formatDateTime(mark.runAtMs, false, false, pref);
	const runs = totalRuns(mark.counts);
	if (runs > 1) {
		return [`${runs.toString()} runs around ${when}, ${durationNote(mark)}`, ...countNotes(mark.counts)].join("\n");
	}
	const parts = [MARK_LABEL[mark.kind], when];
	if (mark.kind !== "missed") parts.push(formatDuration(mark.durationMs, { seconds: true }));
	return parts.join(", ");
}

function RunTooltip({
	active,
	payload,
	pref,
}: {
	active?: boolean;
	payload?: { payload: ChartSlot }[];
	pref: TimePreferences;
}) {
	const mark = payload?.[0]?.payload.mark;
	if (active !== true || mark === undefined) return null;
	return (
		<div className="rounded-lg border border-line bg-background px-2.5 py-2 font-mono text-[11.5px] whitespace-pre-line shadow-popover">
			{markTip(mark, pref)}
		</div>
	);
}

type BarShapeProps = ComponentProps<typeof Rectangle> & { payload?: ChartSlot };

/** A bar drawn in its run's colour, outlined when its run is the one open. */
function RunBar({ selectedRunId, payload, ...rectangle }: BarShapeProps & { selectedRunId: string | null }) {
	const mark = payload?.mark;
	if (mark === undefined) return null;
	return (
		<Rectangle
			{...rectangle}
			className={cn(
				"fill-(--mark)",
				MARK_CLASS[mark.kind],
				mark.id === selectedRunId && "job-bar-selected stroke-foreground stroke-[1.5px]",
			)}
		/>
	);
}

function Stat({ label, value, sub, bad = false }: { label: string; value: string; sub: string; bad?: boolean }) {
	return (
		<div className="flex min-w-0 flex-col gap-[3px] px-2 py-1.5">
			<span className="text-[12.5px] text-fg3">{label}</span>
			<span
				className={cn("text-[24px] leading-[1.15] font-light tracking-[-0.03em] tabular-nums", bad && "text-bad-fg")}
			>
				{value}
			</span>
			<span className="min-w-0 truncate text-[12px] text-fg3">{sub}</span>
		</div>
	);
}

/** How long runs took, each slice of the range a bar at its median coloured by its worst run, with the success rate and typical duration. */
export function JobChart({
	activity,
	loading,
	error,
	onRetry,
	range,
	onRange,
	startMs,
	selectedRunId,
	firstRun,
	manual,
	runBlocked,
	onOpenRun,
}: {
	activity: JobActivity | undefined;
	loading: boolean;
	error: ConnectError | null;
	onRetry: () => Promise<unknown>;
	range: RangeValue;
	onRange: (range: RangeValue) => void;
	/** Where the activity's window starts. */
	startMs: number;
	selectedRunId: string | null;
	/** When the next run starts, for the empty state; empty when unknown. */
	firstRun: string;
	manual: boolean;
	/** Why no run can start; undefined when one can. */
	runBlocked: string | undefined;
	onOpenRun: (runId: string) => void;
}) {
	const readyHint = manual
		? "Use Run now to start a run."
		: `${firstRun && `The next run starts ${firstRun}. `}Use Run now to try it sooner.`;
	const emptyHint = runBlocked ?? readyHint;
	const pref = useJobTimePreferences();
	const rangeMs = RANGES.find((r) => r.value === range)?.ms ?? 0;
	const bucketCount = BUCKETS[range];
	const marks = bucketMarks(activity?.buckets ?? [], bucketCount, startMs, rangeMs);
	const stats = runStats(activity?.stats);
	const axis = durationAxis(Math.max(0, ...marks.map((m) => m.durationMs)));
	const slots = chartSlots(marks, bucketCount);
	const selectedSlot = slots.find((s) => s.mark?.id === selectedRunId);
	const timeAxis = timeTicks(startMs, range);
	const timeLabels = new Map(
		timeAxis.map((t) => [t.index, range === "24h" ? formatHourMinute(t.atMs, pref) : formatMonthDay(t.atMs, pref)]),
	);
	const present = LEGEND_ORDER.filter((k) => k === "ok" || marks.some((m) => m.kind === k));
	const toggle = (
		<ToggleGroup
			variant="segmented"
			aria-label="Chart time range"
			value={[range]}
			onValueChange={(v: string[]) => {
				const next = RANGES.find((r) => r.value === v[0]);
				if (next !== undefined) onRange(next.value);
			}}
		>
			{RANGES.map((r) => (
				<ToggleGroupItem key={r.value} value={r.value} className="font-mono">
					{r.value}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
	if (error !== null)
		return (
			<Section title="Runs" actions={toggle}>
				<ErrorState error={error} what="run activity" rpc={queryJobActivity} onRetry={onRetry} />
			</Section>
		);
	if (loading)
		return (
			<Section title="Runs" actions={toggle}>
				<Skeleton className="m-5 h-[230px]" />
			</Section>
		);
	if (marks.length === 0)
		return (
			<Section title="Runs" actions={toggle}>
				<div className="flex flex-col gap-1.5 px-6 py-7">
					<h3 className="m-0 text-[16px] font-medium">
						{activity?.lastFinishedRun === undefined ? "No runs yet" : `No runs in the last ${range}`}
					</h3>
					<p className="m-0 text-[13.5px] text-fg2">{emptyHint}</p>
				</div>
			</Section>
		);
	return (
		<Section title="Runs" actions={toggle}>
			<div data-slot="job-chart" className="flex flex-col gap-2.5 px-5 pt-4 pb-3">
				<div className="-mx-2 -mt-1 mb-1.5 grid grid-cols-3 gap-1">
					<Stat
						label="Success rate"
						value={
							stats.successRate === undefined
								? "—"
								: `${stats.successRate === 100 ? "100" : stats.successRate.toFixed(1)}%`
						}
						sub={`last ${range}, retries count as success`}
						bad={stats.successRate !== undefined && stats.successRate < 95}
					/>
					<Stat
						label="Typical duration"
						value={stats.medianMs === undefined ? "—" : formatDuration(stats.medianMs, { seconds: true })}
						sub={`median, last ${range}`}
					/>
					<Stat
						label="Longest run"
						value={stats.longestMs === undefined ? "—" : formatDuration(stats.longestMs, { seconds: true })}
						sub={stats.longestAtMs === undefined ? "" : formatDateTime(stats.longestAtMs, false, false, pref)}
					/>
				</div>
				<ChartContainer
					config={{}}
					role="group"
					data-slot="job-chart"
					aria-label={`Run durations, last ${range}`}
					className="aspect-auto w-full [&_.recharts-wrapper]:cursor-pointer [&_.recharts-bar-rectangle:hover]:opacity-70"
					style={{ height: PLOT_HEIGHT + X_AXIS_HEIGHT }}
				>
					<BarChart
						data={slots}
						onClick={(state) => {
							const mark = slots[Number(state.activeTooltipIndex)]?.mark;
							if (mark !== undefined) onOpenRun(mark.id);
						}}
						margin={{ top: 8, right: 0, bottom: 0, left: 0 }}
						barCategoryGap="30%"
					>
						<CartesianGrid vertical={false} stroke="var(--line)" strokeDasharray="3 3" />
						<XAxis
							dataKey="index"
							ticks={timeAxis.map((t) => t.index)}
							tickFormatter={(index: number) => timeLabels.get(index) ?? ""}
							interval={0}
							tickLine={false}
							height={X_AXIS_HEIGHT}
							axisLine={{ stroke: "var(--line2)" }}
							tick={AXIS_TICK}
						/>
						<YAxis
							domain={[0, axis.maxMs]}
							ticks={axis.ticks}
							tickFormatter={axisLabel}
							tickLine={false}
							axisLine={false}
							width={40}
							tick={AXIS_TICK}
						/>
						{selectedSlot !== undefined && (
							<ReferenceArea x1={selectedSlot.index} x2={selectedSlot.index} fill="var(--fg)" fillOpacity={0.09} />
						)}
						<ChartTooltip cursor={false} content={<RunTooltip pref={pref} />} />
						<Bar
							dataKey="ms"
							shape={<RunBar selectedRunId={selectedRunId} />}
							radius={2}
							minPointSize={MIN_BAR_PX}
							isAnimationActive={false}
						/>
					</BarChart>
				</ChartContainer>
				<div className="flex flex-wrap items-center gap-4 text-[12.5px] text-fg2">
					{present.map((k) => (
						<span key={k} className="inline-flex items-center gap-1.5">
							<i data-slot="job-swatch" className={cn("inline-block size-2.5 rounded-[2px]", MARK_CLASS[k])} />
							{MARK_LABEL[k]}
						</span>
					))}
				</div>
			</div>
		</Section>
	);
}
