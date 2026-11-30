import type { CronRunBucket } from "@gen/loco/deployment/v1/cron_pb";

import { MARK_LABEL, bucketMarks, countNotes, totalRuns, type MarkKind } from "@/pages/cron/chart";

const HOUR_MS = 3_600_000;
const WINDOW_MS = 24 * HOUR_MS;
const MAX_TICKS = 60;

/** One mark on a cron's day: a run that happened, a scheduled time ahead, or an hour of scheduled times. */
export interface Tick {
	key: string;
	/** Where the mark starts, in percent of the line; the middle is now. */
	left: number;
	/** The width in percent for an hour block; unset for a single run or time. */
	width?: number;
	/** A narrow mark, for a line with many of them. */
	thin: boolean;
	kind: MarkKind | "future";
	tip: string;
}

function percentAt(ms: number, nowMs: number): number {
	return 50 + ((ms - nowMs) / WINDOW_MS) * 50;
}

/**
 * The last 24 hours of runs, one mark per bucket, and the next 24 hours of scheduled times on one line.
 * Past `MAX_TICKS` scheduled times the line shows one block per hour.
 */
export function timelineTicks(
	buckets: readonly CronRunBucket[],
	bucketCount: number,
	upcoming: readonly number[],
	nowMs: number,
	clock: (ms: number) => string,
): Tick[] {
	const startMs = nowMs - WINDOW_MS;
	const past = bucketMarks(buckets, bucketCount, startMs, WINDOW_MS);
	const thin = past.length > MAX_TICKS;
	const ticks: Tick[] = past.map((mark) => {
		const runs = totalRuns(mark.counts);
		return {
			key: mark.id,
			left: percentAt(mark.atMs, nowMs),
			thin,
			kind: mark.kind,
			tip:
				runs > 1
					? [`${runs.toString()} runs around ${clock(mark.atMs)}`, ...countNotes(mark.counts)].join("\n")
					: `${MARK_LABEL[mark.kind]}, ${clock(mark.atMs)}`,
		};
	});
	const future = upcoming.filter((t) => t > nowMs && t - nowMs <= WINDOW_MS);
	if (future.length <= MAX_TICKS)
		return [
			...ticks,
			...future.map((t) => ({
				key: `f${t.toString()}`,
				left: percentAt(t, nowMs),
				thin: false,
				kind: "future" as const,
				tip: `Scheduled, ${clock(t)}`,
			})),
		];
	const nowHour = Math.floor(nowMs / HOUR_MS) * HOUR_MS;
	for (let k = 0; k < 24; k++) {
		const start = nowHour + k * HOUR_MS;
		const times = future.filter((t) => t >= start && t < start + HOUR_MS);
		if (times.length === 0) continue;
		const left = Math.max(50, percentAt(start, nowMs));
		ticks.push({
			key: `n${start.toString()}`,
			left,
			width: Math.min(100, percentAt(start + HOUR_MS, nowMs)) - left,
			thin: false,
			kind: "future",
			tip: `Scheduled ${times.map(clock).join(", ")}`,
		});
	}
	return ticks;
}
