import type { ConnectError } from "@connectrpc/connect";
import { queryCronActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { CronActivity } from "@gen/loco/resource/v1/resource_pb";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { formatDateTime, formatHourMinute, formatMonthDay, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { cn } from "@/lib/utils";

import {
	BUCKETS,
	MARK_CLASS,
	MARK_LABEL,
	RANGES,
	axisLabel,
	bucketMarks,
	countNotes,
	durationAxis,
	runStats,
	timeTicks,
	totalRuns,
	type MarkKind,
	type RangeValue,
	type RunMark,
} from "./chart";
import { durationLabel } from "./runs";

const MIN_BAR_PCT = 0.5;
const BAR_FILL = 0.7;
const PLOT_HEIGHT = 170;
const MIN_BAR_PX = 3;
const MISSED_BAR_PX = 5;

const LEGEND_ORDER: MarkKind[] = ["ok", "retry", "fail", "missed", "stopped", "active"];

function markTip(mark: RunMark, pref: TimePreferences): string {
	const when = formatDateTime(mark.runAtMs, false, false, pref);
	const runs = totalRuns(mark.counts);
	if (runs > 1) {
		return [
			`${runs.toString()} runs around ${when}, median ${durationLabel(mark.durationMs)}, longest ${durationLabel(mark.longestMs)}`,
			...countNotes(mark.counts),
		].join("\n");
	}
	const parts = [MARK_LABEL[mark.kind], when];
	if (mark.kind !== "missed") parts.push(durationLabel(mark.durationMs));
	return parts.join(", ");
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

/** How long each run took, the worst run of each slice of the range as a bar, with the success rate and typical duration. */
export function CronChart({
	activity,
	loading,
	error,
	onRetry,
	range,
	onRange,
	startMs,
	selectedRunId,
	firstRun,
	nowMs,
	onOpenRun,
}: {
	activity: CronActivity | undefined;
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
	nowMs: number;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	const rangeMs = RANGES.find((r) => r.value === range)?.ms ?? 0;
	const bucketCount = BUCKETS[range];
	const marks = bucketMarks(activity?.buckets ?? [], bucketCount, startMs, rangeMs);
	const stats = runStats(activity?.stats);
	const axis = durationAxis(Math.max(0, ...marks.map((m) => m.durationMs)));
	const barPct = Math.max(MIN_BAR_PCT, (100 / bucketCount) * BAR_FILL);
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
				<ErrorState error={error} what="run activity" rpc={queryCronActivity} onRetry={onRetry} />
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
					<p className="m-0 text-[13.5px] text-fg2">
						{firstRun === "" ? "" : `The next run starts ${firstRun}. `}Use Run now to try it sooner.
					</p>
				</div>
			</Section>
		);
	return (
		<Section title="Runs" actions={toggle}>
			<div data-slot="cron-chart" className="flex flex-col gap-2.5 px-5 pt-4 pb-3">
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
						value={stats.medianMs === undefined ? "—" : durationLabel(stats.medianMs)}
						sub={`median, last ${range}`}
					/>
					<Stat
						label="Longest run"
						value={stats.longestMs === undefined ? "—" : durationLabel(stats.longestMs)}
						sub={stats.longestAtMs === undefined ? "" : formatDateTime(stats.longestAtMs, false, false, pref)}
					/>
				</div>
				<div className="flex flex-col gap-1.5 pl-10">
					<div
						className="relative"
						style={{ height: PLOT_HEIGHT }}
						role="group"
						aria-label={`Run durations, last ${range}`}
					>
						{axis.ticks.map((t) => (
							<div
								key={t}
								aria-hidden="true"
								className={cn(
									"absolute right-0 left-0 border-t",
									t === 0 ? "border-line2" : "border-dashed border-line",
								)}
								style={{ top: `${((1 - t / axis.maxMs) * 100).toFixed(2)}%` }}
							>
								<span className="absolute -top-2 -left-10 w-8 text-right font-mono text-[10.5px] leading-4 text-fg4">
									{axisLabel(t)}
								</span>
							</div>
						))}
						{marks.map((mark) => {
							const left = ((mark.atMs - startMs) / rangeMs) * 100 - barPct / 2;
							const height =
								mark.kind === "missed"
									? MISSED_BAR_PX
									: Math.max(MIN_BAR_PX, (mark.durationMs / axis.maxMs) * PLOT_HEIGHT);
							const selected = mark.id === selectedRunId;
							return (
								<Tooltip key={mark.id}>
									<TooltipTrigger
										render={<button type="button" />}
										data-slot="cron-bar"
										data-selected={selected ? "" : undefined}
										aria-label={markTip(mark, pref).replaceAll("\n", ", ")}
										onClick={() => {
											onOpenRun(mark.id);
										}}
										className="group/bar absolute bottom-0 flex h-full cursor-pointer items-end border-0 bg-transparent p-0 outline-none data-selected:bg-[color-mix(in_oklch,var(--fg)_9%,transparent)]"
										style={{ left: `${left.toFixed(2)}%`, width: `${barPct.toFixed(2)}%` }}
									>
										<span
											className={cn(
												"block w-full rounded-[2px] group-hover/bar:opacity-70 group-focus-visible/bar:opacity-70 group-data-selected/bar:ring-[1.5px] group-data-selected/bar:ring-foreground",
												MARK_CLASS[mark.kind],
											)}
											style={{ height }}
										/>
									</TooltipTrigger>
									<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">
										{markTip(mark, pref)}
									</TooltipContent>
								</Tooltip>
							);
						})}
					</div>
					<div className="relative h-4" aria-hidden="true">
						{timeTicks(nowMs, range).map((t) => (
							<span
								key={t.atMs}
								className="absolute -translate-x-1/2 font-mono text-[10.5px] whitespace-nowrap text-fg4"
								style={{ left: `${(t.at * 100).toFixed(2)}%` }}
							>
								{range === "24h" ? formatHourMinute(t.atMs, pref) : formatMonthDay(t.atMs, pref)}
							</span>
						))}
					</div>
				</div>
				<div className="flex flex-wrap items-center gap-4 text-[12.5px] text-fg2">
					{present.map((k) => (
						<span key={k} className="inline-flex items-center gap-1.5">
							<i data-slot="cron-swatch" className={cn("inline-block size-2.5 rounded-[2px]", MARK_CLASS[k])} />
							{MARK_LABEL[k]}
						</span>
					))}
				</div>
			</div>
		</Section>
	);
}
