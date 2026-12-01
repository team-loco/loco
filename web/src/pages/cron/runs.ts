import {
	CronMissedReason,
	CronRunOutcome,
	CronRunTrigger,
	type CronRun,
	type CronRunAttempt,
} from "@gen/loco/deployment/v1/cron_pb";

import { principalLabel } from "@/lib/deployment-utils";
import { formatDateTime, formatWeekdayDate, maybeTsMs, shortDurationLabel, type TimePreferences } from "@/lib/time";
import { formatShortId } from "@/lib/utils";
import { queryStr, quoteValue } from "@/pages/observability/query";

export const ALL = "all";

export const OUTCOME_FILTERS: { value: string; label: string; outcomes: CronRunOutcome[] }[] = [
	{ value: ALL, label: "All runs", outcomes: [] },
	{ value: "queued", label: "Queued", outcomes: [CronRunOutcome.PENDING] },
	{ value: "running", label: "Running", outcomes: [CronRunOutcome.RUNNING] },
	{ value: "succeeded", label: "Succeeded", outcomes: [CronRunOutcome.SUCCEEDED] },
	{ value: "failed", label: "Failed", outcomes: [CronRunOutcome.FAILED, CronRunOutcome.TIMED_OUT] },
	{ value: "canceled", label: "Canceled", outcomes: [CronRunOutcome.CANCELED] },
	{ value: "missed", label: "Missed", outcomes: [CronRunOutcome.MISSED] },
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

/** A time with its weekday: "Tue Dec 1, 02:00". */
export function weekdayDateTime(ms: number, pref: TimePreferences): string {
	return `${formatWeekdayDate(ms, pref).split(",")[0] ?? ""} ${formatDateTime(ms, false, false, pref)}`;
}

/** "in 4h 4m" for a time ahead, "19h 55m ago" for one behind: the two largest units. */
export function preciseRelativeLabel(ms: number, nowMs: number): string {
	const diff = ms - nowMs;
	const minutes = Math.floor(Math.abs(diff) / 60_000);
	if (minutes < 1) return diff >= 0 ? "in under a minute" : "just now";
	const days = Math.floor(minutes / 1440);
	const hours = Math.floor((minutes % 1440) / 60);
	const rest = minutes % 60;
	const text =
		days > 0
			? `${days.toString()}d ${hours.toString()}h`
			: hours > 0
				? `${hours.toString()}h ${rest.toString()}m`
				: `${rest.toString()}m`;
	return diff >= 0 ? `in ${text}` : `${text} ago`;
}

/** "in 5m" for a time ahead, "5m ago" for one behind. */
export function relativeLabel(ms: number, nowMs: number): string {
	const diff = ms - nowMs;
	if (Math.abs(diff) < 60_000) return diff >= 0 ? "in under a minute" : "just now";
	const short = shortDurationLabel(Math.abs(diff));
	return diff >= 0 ? `in ${short}` : `${short} ago`;
}

/** Whether a run still holds its job's single run slot. */
export function isActiveOutcome(outcome: CronRunOutcome): boolean {
	return outcome === CronRunOutcome.PENDING || outcome === CronRunOutcome.RUNNING;
}

const MISSED_REASONS: Partial<Record<CronMissedReason, string>> = {
	[CronMissedReason.CLUSTER_DOWN]: "The cluster was down",
	[CronMissedReason.STILL_RUNNING]: "The previous run was still going",
	[CronMissedReason.BACKLOG]: "Waiting to save finished runs",
	[CronMissedReason.SCHEDULE_CHANGED]: "The schedule changed",
};

/** The region to send Run now to: undefined runs every region the job runs in, which is what all of them selected means. */
export function runRegions(selected: readonly string[], all: readonly string[]): readonly string[] | undefined {
	return all.every((region) => selected.includes(region)) ? undefined : selected;
}

/** A time in the job's own time zone with its weekday: "Wed Nov 11, 02:00". An empty zone is UTC. */
export function weekdayDateTimeIn(ms: number, timeZone: string, pref: TimePreferences): string {
	const parts = new Intl.DateTimeFormat("en-US", {
		timeZone: timeZone === "" ? "UTC" : timeZone,
		weekday: "short",
		month: "short",
		day: "numeric",
		hour: "2-digit",
		minute: "2-digit",
		hourCycle: pref.clock === "12" ? "h12" : "h23",
	}).formatToParts(ms);
	const part = (type: string) => parts.find((p) => p.type === type)?.value ?? "";
	const period = part("dayPeriod") === "" ? "" : ` ${part("dayPeriod")}`;
	return `${part("weekday")} ${part("month")} ${part("day")}, ${part("hour")}:${part("minute")}${period}`;
}

/** How long an attempt took: its own times when they differ, else the run's duration for a run of one attempt. */
export function attemptDurationMs(attempt: CronRunAttempt, run: CronRun, nowMs: number): number | undefined {
	const started = maybeTsMs(attempt.startedAt);
	const finished = maybeTsMs(attempt.finishedAt) ?? nowMs;
	if (started !== undefined && finished > started) return finished - started;
	return run.attempts.length === 1 ? runDurationMs(run, nowMs) : undefined;
}

/** How one attempt ended: running until it finishes, then by its exit code. */
export function attemptOutcome(attempt: CronRunAttempt): CronRunOutcome {
	if (attempt.finishedAt === undefined) return CronRunOutcome.RUNNING;
	return attempt.exitCode === 0 ? CronRunOutcome.SUCCEEDED : CronRunOutcome.FAILED;
}

/** Why a missed run started no run. */
export function missedReasonLabel(reason: CronMissedReason): string {
	return MISSED_REASONS[reason] ?? "Unknown reason";
}

/** What started a run: the schedule, or a manual trigger with the person who pressed Run now; a missed run says why it started none, naming the run still going when it is known. */
export function triggerLabel(run: CronRun): string {
	if (run.blockedByRunId !== "") return `Run ${formatShortId(run.blockedByRunId)} was still going`;
	if (run.outcome === CronRunOutcome.MISSED) return missedReasonLabel(run.missedReason);
	if (run.trigger !== CronRunTrigger.MANUAL) return "Schedule";
	return run.requestedBy === undefined
		? "Manually triggered"
		: `Manually triggered by ${principalLabel(run.requestedBy)}`;
}

const LOG_MARGIN_MS = 60_000;

/** The time to read logs over: a minute before the start to two minutes after the end, or now while running. */
export function logWindow(startedMs: number | undefined, finishedMs: number | undefined, nowMs: number) {
	return {
		from: (startedMs ?? nowMs) - LOG_MARGIN_MS,
		to: finishedMs === undefined ? nowMs : finishedMs + LOG_MARGIN_MS * 2,
	};
}

/** The log query that selects every attempt of one run. */
export function runLogQuery(runId: string): string {
	return queryStr([{ key: "run", value: quoteValue(runId), neg: false }], "");
}
