import type { CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { runAtMs, runKind, type MarkKind } from "@/pages/cron/chart";

const HOUR_MS = 3_600_000;
const WINDOW_MS = 24 * HOUR_MS;
const MAX_TICKS = 60;

const LABEL: Record<MarkKind, string> = {
	ok: "Succeeded",
	retry: "Succeeded on retry",
	fail: "Failed",
	missed: "Missed",
	stopped: "Canceled",
	active: "Running",
};

const RANK: Record<MarkKind, number> = { ok: 0, stopped: 1, missed: 2, active: 3, retry: 4, fail: 5 };

/** One mark on a cron's day: a run that happened, a scheduled time ahead, or an hour of either. */
export interface Tick {
	key: string;
	/** Where the mark starts, in percent of the line; the middle is now. */
	left: number;
	/** The width in percent for an hour block; unset for a single run. */
	width?: number;
	kind: MarkKind | "future";
	tip: string;
}

function percentAt(ms: number, nowMs: number): number {
	return 50 + ((ms - nowMs) / WINDOW_MS) * 50;
}

/**
 * The last 24 hours of runs and the next 24 hours of scheduled times on one line. Past ten dozen marks
 * the line shows one block per hour, coloured by the worst run of that hour.
 */
export function timelineTicks(
	runs: readonly CronRun[],
	upcoming: readonly number[],
	nowMs: number,
	clock: (ms: number) => string,
): Tick[] {
	const past = runs.filter((r) => nowMs - runAtMs(r) <= WINDOW_MS && runAtMs(r) <= nowMs);
	const future = upcoming.filter((t) => t - nowMs <= WINDOW_MS);
	if (past.length + future.length <= MAX_TICKS) {
		return [
			...past.map((r) => ({
				key: r.id,
				left: percentAt(runAtMs(r), nowMs),
				kind: runKind(r),
				tip: `${LABEL[runKind(r)]}, ${clock(runAtMs(r))}`,
			})),
			...future.map((t) => ({
				key: `f${t.toString()}`,
				left: percentAt(t, nowMs),
				kind: "future" as const,
				tip: `Scheduled, ${clock(t)}`,
			})),
		];
	}
	const ticks: Tick[] = [];
	const nowHour = Math.floor(nowMs / HOUR_MS) * HOUR_MS;
	for (let k = 23; k >= 0; k--) {
		const start = nowHour - k * HOUR_MS;
		const inHour = past.filter((r) => runAtMs(r) >= start && runAtMs(r) < start + HOUR_MS);
		const worst = inHour.reduce<CronRun | undefined>(
			(a, r) => (a === undefined || RANK[runKind(r)] > RANK[runKind(a)] ? r : a),
			undefined,
		);
		if (worst === undefined) continue;
		const bad = inHour
			.filter((r) => runKind(r) !== "ok")
			.toSorted((a, b) => runAtMs(a) - runAtMs(b))
			.map((r) => `${LABEL[runKind(r)]} at ${clock(runAtMs(r))}`);
		const left = Math.max(0, percentAt(start, nowMs));
		ticks.push({
			key: `p${start.toString()}`,
			left,
			width: Math.min(50, percentAt(start + HOUR_MS, nowMs)) - left,
			kind: runKind(worst),
			tip: [`${clock(start)} to ${clock(start + HOUR_MS)}`, ...(bad.length > 0 ? bad : ["Every run succeeded"])].join(
				"\n",
			),
		});
	}
	for (let k = 0; k < 24; k++) {
		const start = nowHour + k * HOUR_MS;
		const times = future.filter((t) => t >= start && t < start + HOUR_MS);
		if (times.length === 0) continue;
		const left = Math.max(50, percentAt(start, nowMs));
		ticks.push({
			key: `n${start.toString()}`,
			left,
			width: Math.min(100, percentAt(start + HOUR_MS, nowMs)) - left,
			kind: "future",
			tip: `Scheduled ${times.map(clock).join(", ")}`,
		});
	}
	return ticks;
}
