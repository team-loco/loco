import { CronRunOutcome, type CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { maybeTsMs, shortDurationLabel } from "@/lib/time";

export const ALL = "all";

export const OUTCOME_FILTERS: { value: string; label: string; outcomes: CronRunOutcome[] }[] = [
	{ value: ALL, label: "All runs", outcomes: [] },
	{ value: "running", label: "Running", outcomes: [CronRunOutcome.PENDING, CronRunOutcome.RUNNING] },
	{ value: "succeeded", label: "Succeeded", outcomes: [CronRunOutcome.SUCCEEDED] },
	{ value: "failed", label: "Failed", outcomes: [CronRunOutcome.FAILED, CronRunOutcome.TIMED_OUT] },
	{ value: "canceled", label: "Canceled", outcomes: [CronRunOutcome.CANCELED] },
];

/** The outcomes a filter value lists; none lists every run. */
export function filterOutcomes(value: string): CronRunOutcome[] {
	return OUTCOME_FILTERS.find((f) => f.value === value)?.outcomes ?? [];
}

/** How long a run took, or has been running; undefined before it started. */
export function runDurationMs(run: CronRun, nowMs: number): number | undefined {
	const started = maybeTsMs(run.startedAt);
	if (started === undefined) return undefined;
	return Math.max(0, (maybeTsMs(run.finishedAt) ?? nowMs) - started);
}

/** A duration as "42s", "3m 05s" or "1h 02m". */
export function durationLabel(ms: number): string {
	const seconds = Math.round(ms / 1000);
	if (seconds < 60) return `${seconds.toString()}s`;
	const minutes = Math.floor(seconds / 60);
	if (minutes < 60) return `${minutes.toString()}m ${(seconds % 60).toString().padStart(2, "0")}s`;
	return `${Math.floor(minutes / 60).toString()}h ${(minutes % 60).toString().padStart(2, "0")}m`;
}

/** "in 5m" for a time ahead, "5m ago" for one behind. */
export function relativeLabel(ms: number, nowMs: number): string {
	const diff = ms - nowMs;
	if (Math.abs(diff) < 60_000) return diff >= 0 ? "in under a minute" : "just now";
	const short = shortDurationLabel(Math.abs(diff));
	return diff >= 0 ? `in ${short}` : `${short} ago`;
}
