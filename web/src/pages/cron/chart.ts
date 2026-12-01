import type { Duration } from "@bufbuild/protobuf/wkt";
import {
	CronRunOutcome,
	type CronRun,
	type CronRunBucket,
	type CronRunCounts,
	type CronRunStats,
} from "@gen/loco/deployment/v1/cron_pb";

import { maybeTsMs } from "@/lib/time";

import { durationLabel } from "./runs";

const HOUR_MS = 3_600_000;
const DAY_MS = 24 * HOUR_MS;

export const RANGES = [
	{ value: "24h", ms: DAY_MS },
	{ value: "7d", ms: 7 * DAY_MS },
	{ value: "30d", ms: 30 * DAY_MS },
] as const;

export type RangeValue = (typeof RANGES)[number]["value"];

/** How a run shows in the chart and its legend. */
export type MarkKind = "ok" | "retry" | "fail" | "missed" | "stopped" | "active";

export const MARK_LABEL: Record<MarkKind, string> = {
	ok: "Succeeded",
	retry: "Succeeded on retry",
	fail: "Failed",
	missed: "Missed",
	stopped: "Canceled",
	active: "Running",
};

/** The colour of a mark as a CSS variable: `bg-(--mark)` paints it, `fill-(--mark)` fills a chart bar. */
export const MARK_CLASS: Record<MarkKind, string> = {
	ok: "[--mark:color-mix(in_oklch,var(--ok)_72%,var(--bg))] bg-(--mark)",
	retry: "[--mark:var(--color-warn)] bg-(--mark)",
	fail: "[--mark:var(--color-err)] bg-(--mark)",
	missed: "[--mark:color-mix(in_oklch,var(--fg)_22%,var(--bg))] bg-(--mark)",
	stopped: "[--mark:color-mix(in_oklch,var(--fg)_22%,var(--bg))] bg-(--mark)",
	active: "[--mark:var(--color-info)] bg-(--mark)",
};

export function runKind(run: CronRun): MarkKind {
	switch (run.outcome) {
		case CronRunOutcome.SUCCEEDED:
			return run.attemptCount > 1 ? "retry" : "ok";
		case CronRunOutcome.FAILED:
		case CronRunOutcome.TIMED_OUT:
			return "fail";
		case CronRunOutcome.MISSED:
			return "missed";
		case CronRunOutcome.CANCELED:
			return "stopped";
		case CronRunOutcome.PENDING:
		case CronRunOutcome.RUNNING:
		case CronRunOutcome.UNSPECIFIED:
			return "active";
	}
}

/** When a run began, or for one that has not started, when it was due. */
export function runAtMs(run: CronRun): number {
	return maybeTsMs(run.startedAt) ?? maybeTsMs(run.scheduledAt) ?? 0;
}

/** One bar of the runs chart: an equal slice of the window, coloured by its worst run. */
export interface RunMark {
	/** The run a click opens. */
	id: string;
	/** The bucket's place among the window's equal slices. */
	index: number;
	/** Where the bar sits: the middle of its slice of the window. */
	atMs: number;
	/** When the bar's run began, for tooltips; for a bar of several runs, the worst one's. */
	runAtMs: number;
	/** The bar's height: the median of its succeeded, failed and timed-out runs, or its longest run without any. */
	durationMs: number;
	/** The slice's longest run, a running run counted until now. */
	longestMs: number;
	kind: MarkKind;
	/** The runs the bar stands for. */
	counts: CronRunCounts;
}

/** How long a protobuf duration lasts. */
export function durationToMs(d: Duration | undefined): number {
	return d === undefined ? 0 : Number(d.seconds) * 1000 + d.nanos / 1e6;
}

/** The runs of each bucket as bars; buckets split the window into bucketCount equal slices. */
export function bucketMarks(
	buckets: readonly CronRunBucket[],
	bucketCount: number,
	startMs: number,
	windowMs: number,
): RunMark[] {
	return buckets.flatMap((bucket) => {
		const run = bucket.worstRun;
		if (run === undefined || bucket.counts === undefined) return [];
		return [
			{
				id: run.id,
				index: bucket.index,
				atMs: startMs + ((bucket.index + 0.5) / bucketCount) * windowMs,
				runAtMs: runAtMs(run),
				durationMs: durationToMs(bucket.medianDuration),
				longestMs: durationToMs(bucket.longestDuration),
				kind: runKind(run),
				counts: bucket.counts,
			},
		];
	});
}

/** A bar's duration for its tooltip: median and longest when it has succeeded, failed or timed-out runs. */
export function durationNote(mark: RunMark): string {
	const { succeeded, failed, timedOut } = mark.counts;
	if (succeeded + failed + timedOut === 0) return durationLabel(mark.durationMs);
	return `median ${durationLabel(mark.durationMs)}, longest ${durationLabel(mark.longestMs)}`;
}

/** The runs in a bucket that did not succeed first time, one line per kind: "2 failed". */
export function countNotes(counts: CronRunCounts): string[] {
	const notes: [number, string][] = [
		[counts.failed + counts.timedOut, "failed"],
		[counts.retried, "succeeded on retry"],
		[counts.missed, "missed"],
		[counts.canceled, "canceled"],
		[counts.active, "running"],
	];
	return notes.filter(([n]) => n > 0).map(([n, label]) => `${n.toString()} ${label}`);
}

/** The runs a counts message adds up. */
export function totalRuns(counts: CronRunCounts): number {
	return counts.succeeded + counts.failed + counts.timedOut + counts.canceled + counts.missed + counts.active;
}

export interface RunStats {
	/** Share of finished runs that succeeded, retried or not, from 0 to 100; undefined with none. */
	successRate: number | undefined;
	medianMs: number | undefined;
	longestMs: number | undefined;
	longestAtMs: number | undefined;
}

/** The statistics the API computed for the window. */
export function runStats(stats: CronRunStats | undefined): RunStats {
	const longest = stats?.longestRun;
	const started = maybeTsMs(longest?.startedAt);
	const finished = maybeTsMs(longest?.finishedAt);
	return {
		successRate: stats?.successRate === undefined ? undefined : stats.successRate * 100,
		medianMs: stats?.successRate === undefined ? undefined : durationToMs(stats.medianDuration),
		longestMs: started === undefined || finished === undefined ? undefined : finished - started,
		longestAtMs: started,
	};
}

const AXIS_STEPS_S = [5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200];

/** Evenly spaced duration ticks from zero up to the first step at or above the longest bar. */
export function durationAxis(maxMs: number): { ticks: number[]; maxMs: number } {
	const raw = Math.max(maxMs, 1000);
	const step = (AXIS_STEPS_S.find((s) => raw / (s * 1000) <= 4) ?? 7200) * 1000;
	const top = Math.ceil(raw / step) * step;
	const ticks: number[] = [];
	for (let v = 0; v <= top; v += step) ticks.push(v);
	return { ticks, maxMs: top };
}

const TICK_STEP_MS: Record<RangeValue, number> = { "24h": 4 * HOUR_MS, "7d": DAY_MS, "30d": 5 * DAY_MS };

/** Where the time axis is labelled: whole steps inside the range, away from both edges, as the bucket each falls in. */
export function timeTicks(nowMs: number, range: RangeValue): { atMs: number; index: number }[] {
	const rangeMs = RANGES.find((r) => r.value === range)?.ms ?? DAY_MS;
	const step = TICK_STEP_MS[range];
	const from = nowMs - rangeMs;
	const ticks: { atMs: number; index: number }[] = [];
	for (let t = Math.ceil(from / step) * step; t <= nowMs; t += step) {
		const at = (t - from) / rangeMs;
		if (at > 0.04 && at < 0.96) ticks.push({ atMs: t, index: Math.floor(at * BUCKETS[range]) });
	}
	return ticks;
}

/** One column of the runs chart: a bucket of the window with the bar its runs draw, if any. */
export interface ChartSlot {
	index: number;
	mark: RunMark | undefined;
	/** The bar's height in milliseconds; a missed run has no duration and draws a short stub. */
	barMs: number | undefined;
}

const MISSED_STUB_SHARE = 0.03;

/** Every bucket of the window as a column, in order, so each bar keeps its place and width. */
export function chartSlots(marks: readonly RunMark[], bucketCount: number, axisMaxMs: number): ChartSlot[] {
	const byIndex = new Map(marks.map((m) => [m.index, m]));
	return Array.from({ length: bucketCount }, (_, index) => {
		const mark = byIndex.get(index);
		const barMs =
			mark === undefined ? undefined : mark.kind === "missed" ? axisMaxMs * MISSED_STUB_SHARE : mark.durationMs;
		return { index, mark, barMs };
	});
}

/** A tick label such as "30s", "5m" or "2h". */
export function axisLabel(ms: number): string {
	if (ms === 0) return "0";
	if (ms < 60_000) return `${(ms / 1000).toString()}s`;
	if (ms < HOUR_MS) return `${(ms / 60_000).toString()}m`;
	return `${(ms / HOUR_MS).toString()}h`;
}

/** The range the chart opens on. */
export const DEFAULT_RANGE: RangeValue = "24h";

/** How many buckets split each range into bars wide enough to read. */
export const BUCKETS: Record<RangeValue, number> = { "24h": 96, "7d": 84, "30d": 60 };
