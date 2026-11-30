import { CronRunOutcome, type CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { maybeTsMs } from "@/lib/time";

import { runDurationMs } from "./runs";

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

export const MARK_CLASS: Record<MarkKind, string> = {
	ok: "bg-[color-mix(in_oklch,var(--ok)_72%,var(--bg))]",
	retry: "bg-warn",
	fail: "bg-err",
	missed: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	stopped: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	active: "bg-info",
};

/** The worst kinds win when several runs share one bar. */
const RANK: Record<MarkKind, number> = { ok: 0, stopped: 1, missed: 2, active: 3, retry: 4, fail: 5 };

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

function durationOf(run: CronRun, nowMs: number): number {
	return run.outcome === CronRunOutcome.MISSED ? 0 : (runDurationMs(run, nowMs) ?? 0);
}

/** The run with the worst kind; the first of equals. */
export function worstRun(runs: readonly CronRun[]): CronRun | undefined {
	return runs.reduce<CronRun | undefined>(
		(worst, r) => (worst === undefined || RANK[runKind(r)] > RANK[runKind(worst)] ? r : worst),
		undefined,
	);
}

/** One bar: a run, or the worst run of the time slice it stands for. */
export interface RunMark {
	/** The run a click opens. */
	id: string;
	/** The region of the run; empty for a bar that stands for several. */
	region: string;
	atMs: number;
	durationMs: number;
	kind: MarkKind;
	/** Every run the bar stands for. */
	ids: string[];
	/** Runs in the bar that did not succeed first time, by kind. */
	notes: { atMs: number; kind: MarkKind }[];
}

/** The runs inside a range as bars, oldest first; past maxMarks runs, runs share a bar per time slice. */
export function chartMarks(runs: readonly CronRun[], nowMs: number, rangeMs: number, maxMarks: number): RunMark[] {
	const from = nowMs - rangeMs;
	const inRange = runs.filter((r) => runAtMs(r) >= from).toSorted((a, b) => runAtMs(a) - runAtMs(b));
	const single = (r: CronRun): RunMark => ({
		id: r.id,
		region: r.region,
		atMs: runAtMs(r),
		durationMs: durationOf(r, nowMs),
		kind: runKind(r),
		ids: [r.id],
		notes: [],
	});
	if (inRange.length <= maxMarks) return inRange.map(single);
	const slice = rangeMs / maxMarks;
	const slots = new Map<number, CronRun[]>();
	for (const r of inRange) {
		const slot = Math.min(maxMarks - 1, Math.floor((runAtMs(r) - from) / slice));
		slots.set(slot, [...(slots.get(slot) ?? []), r]);
	}
	return [...slots.entries()].flatMap(([slot, group]) => {
		const worst = worstRun(group);
		if (worst === undefined) return [];
		return [
			{
				id: worst.id,
				region: "",
				atMs: from + (slot + 0.5) * slice,
				durationMs: Math.max(...group.map((r) => durationOf(r, nowMs))),
				kind: runKind(worst),
				ids: group.map((r) => r.id),
				notes: group.filter((r) => runKind(r) !== "ok").map((r) => ({ atMs: runAtMs(r), kind: runKind(r) })),
			},
		];
	});
}

export interface RunStats {
	/** Share of finished runs that succeeded, retried or not; undefined with none. */
	successRate: number | undefined;
	medianMs: number | undefined;
	longestMs: number | undefined;
	longestAtMs: number | undefined;
}

/** Statistics over the finished runs in a range; missed, queued and running runs never finished and do not count. */
export function runStats(runs: readonly CronRun[], nowMs: number, rangeMs: number): RunStats {
	const from = nowMs - rangeMs;
	const done = runs.filter((r) => {
		const kind = runKind(r);
		return runAtMs(r) >= from && kind !== "active" && kind !== "missed" && kind !== "stopped";
	});
	if (done.length === 0)
		return { successRate: undefined, medianMs: undefined, longestMs: undefined, longestAtMs: undefined };
	const timed = done.map((r) => ({ atMs: runAtMs(r), ms: durationOf(r, nowMs) })).toSorted((a, b) => a.ms - b.ms);
	const longest = timed[timed.length - 1];
	const succeeded = done.filter((r) => r.outcome === CronRunOutcome.SUCCEEDED).length;
	return {
		successRate: (succeeded / done.length) * 100,
		medianMs: timed[Math.floor(timed.length / 2)]?.ms,
		longestMs: longest?.ms,
		longestAtMs: longest?.atMs,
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

/** Where the time axis is labelled: whole steps inside the range, away from both edges. */
export function timeTicks(nowMs: number, range: RangeValue): { atMs: number; at: number }[] {
	const rangeMs = RANGES.find((r) => r.value === range)?.ms ?? DAY_MS;
	const step = TICK_STEP_MS[range];
	const from = nowMs - rangeMs;
	const ticks: { atMs: number; at: number }[] = [];
	for (let t = Math.ceil(from / step) * step; t <= nowMs; t += step) {
		const at = (t - from) / rangeMs;
		if (at > 0.04 && at < 0.96) ticks.push({ atMs: t, at });
	}
	return ticks;
}

/** A tick label such as "30s", "5m" or "2h". */
export function axisLabel(ms: number): string {
	if (ms === 0) return "0";
	if (ms < 60_000) return `${(ms / 1000).toString()}s`;
	if (ms < HOUR_MS) return `${(ms / 60_000).toString()}m`;
	return `${(ms / HOUR_MS).toString()}h`;
}

/** The range that shows enough runs to read: a day for jobs more than hourly, a week for daily, else a month. */
export function defaultRange(stepMs: number | undefined): RangeValue {
	if (stepMs === undefined) return "30d";
	return stepMs < HOUR_MS ? "24h" : stepMs < DAY_MS ? "7d" : "30d";
}
