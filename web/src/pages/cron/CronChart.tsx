import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { listCronRuns } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { formatClock, formatDateTime, formatMonthDay, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { cn } from "@/lib/utils";

import {
	RANGES,
	axisLabel,
	chartMarks,
	durationAxis,
	runStats,
	timeTicks,
	type MarkKind,
	type RangeValue,
	type RunMark,
} from "./chart";
import { durationLabel } from "./runs";

const POLL_MS = 10_000;
const MAX_RUNS = 200;
const MAX_BARS = 160;
const MIN_BAR_PCT = 0.2;
const MAX_BAR_PCT = 1.6;
const PLOT_HEIGHT = 170;
const MIN_BAR_PX = 3;
const MISSED_BAR_PX = 5;

const MARK_LABEL: Record<MarkKind, string> = {
	ok: "Succeeded",
	retry: "Succeeded on retry",
	fail: "Failed",
	missed: "Missed",
	stopped: "Canceled",
	active: "Running",
};

const MARK_CLASS: Record<MarkKind, string> = {
	ok: "bg-[color-mix(in_oklch,var(--ok)_72%,var(--bg))]",
	retry: "bg-warn",
	fail: "bg-err",
	missed: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	stopped: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	active: "bg-info",
};

const LEGEND_ORDER: MarkKind[] = ["ok", "retry", "fail", "missed", "stopped", "active"];

function markTip(mark: RunMark, showRegion: boolean, pref: TimePreferences): string {
	const when = formatDateTime(mark.atMs, false, false, pref);
	if (mark.ids.length > 1) {
		const notes = mark.notes.map((n) => `${MARK_LABEL[n.kind]} at ${formatClock(n.atMs, false, pref)}`);
		return [`${String(mark.ids.length)} runs around ${when}, longest ${durationLabel(mark.durationMs)}`, ...notes].join(
			"\n",
		);
	}
	const parts = [MARK_LABEL[mark.kind], when];
	if (showRegion) parts.push(mark.region);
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

/** How long each recent run took, one bar per run, with the success rate and typical duration of the range. */
export function CronChart({
	resourceId,
	environmentId,
	regions,
	range,
	onRange,
	selectedRunId,
	firstRun,
	nowMs,
	onOpenRun,
}: {
	resourceId: string;
	environmentId: string;
	regions: readonly string[];
	range: RangeValue;
	onRange: (range: RangeValue) => void;
	selectedRunId: string | null;
	/** When the first run is due, for the empty state; empty when unknown. */
	firstRun: string;
	nowMs: number;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	const listed = useQuery(
		listCronRuns,
		{ resourceId, environmentId, region: "", outcomes: [], pageSize: MAX_RUNS, pageToken: "" },
		{ placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	const runs = listed.data?.runs ?? [];
	const rangeMs = RANGES.find((r) => r.value === range)?.ms ?? 0;
	const marks = chartMarks(runs, nowMs, rangeMs, MAX_BARS);
	const stats = runStats(runs, nowMs, rangeMs);
	const axis = durationAxis(Math.max(0, ...marks.map((m) => m.durationMs)));
	const from = nowMs - rangeMs;
	const barPct = Math.min(MAX_BAR_PCT, Math.max(MIN_BAR_PCT, (100 / Math.max(marks.length, 24)) * 0.62));
	const split = regions.length > 1 ? regions.length : 1;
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
					{r.label}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
	if (listed.error !== null)
		return (
			<Section title="Runs" actions={toggle}>
				<ErrorState error={listed.error} what="runs" rpc={listCronRuns} onRetry={listed.refetch} />
			</Section>
		);
	if (!listed.isPending && runs.length === 0)
		return (
			<Section title="Runs" actions={toggle}>
				<div className="flex flex-col gap-1.5 px-6 py-7">
					<h3 className="m-0 text-[16px] font-medium">No runs yet</h3>
					<p className="m-0 text-[13.5px] text-fg2">
						{firstRun === "" ? "" : `The first run starts ${firstRun}. `}Use Run now to try it sooner.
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
						sub={`last ${range}`}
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
							const index = Math.max(0, regions.indexOf(mark.region));
							const width = barPct / split;
							const left = ((mark.atMs - from) / rangeMs) * 100 - barPct / 2 + index * width;
							const height =
								mark.kind === "missed"
									? MISSED_BAR_PX
									: Math.max(MIN_BAR_PX, (mark.durationMs / axis.maxMs) * PLOT_HEIGHT);
							const selected = selectedRunId !== null && mark.ids.includes(selectedRunId);
							return (
								<Tooltip key={mark.id}>
									<TooltipTrigger
										render={<button type="button" />}
										data-slot="cron-bar"
										data-selected={selected ? "" : undefined}
										aria-label={markTip(mark, split > 1, pref).replace("\n", ", ")}
										onClick={() => {
											onOpenRun(mark.id);
										}}
										className="group/bar absolute bottom-0 flex h-full cursor-pointer items-end border-0 bg-transparent p-0 outline-none data-selected:bg-[color-mix(in_oklch,var(--fg)_9%,transparent)]"
										style={{ left: `${left.toFixed(2)}%`, width: `${Math.max(width, 0.3).toFixed(2)}%` }}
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
										{markTip(mark, split > 1, pref)}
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
								{range === "24h" ? formatClock(t.atMs, false, pref) : formatMonthDay(t.atMs, pref)}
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
