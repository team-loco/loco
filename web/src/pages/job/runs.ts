import {
	JobMissedReason,
	type JobRun,
	type JobRunAttempt,
	JobRunOutcome,
	JobRunTrigger,
} from "@gen/loco/deployment/v1/job_pb";

import { principalLabel } from "@/lib/deployment-utils";
import { type TimePreferences, formatDateTime, formatWeekdayDate, maybeTsMs } from "@/lib/time";
import { formatShortId } from "@/lib/utils";
import { queryStr, quoteValue } from "@/pages/observability/query";
import { PROBLEM_REASONS } from "@/pages/resource/deployment-progress";

export const ALL = "all";

export const OUTCOME_FILTERS: { value: string; label: string; outcomes: JobRunOutcome[] }[] = [
	{ value: ALL, label: "All runs", outcomes: [] },
	{ value: "queued", label: "Queued", outcomes: [JobRunOutcome.PENDING] },
	{ value: "running", label: "Running", outcomes: [JobRunOutcome.RUNNING] },
	{ value: "succeeded", label: "Succeeded", outcomes: [JobRunOutcome.SUCCEEDED] },
	{ value: "failed", label: "Failed", outcomes: [JobRunOutcome.FAILED, JobRunOutcome.TIMED_OUT] },
	{ value: "canceled", label: "Canceled", outcomes: [JobRunOutcome.CANCELED] },
	{ value: "missed", label: "Missed", outcomes: [JobRunOutcome.MISSED] },
];

/** The outcomes a filter value lists; none lists every run. */
export function filterOutcomes(value: string): JobRunOutcome[] {
	return OUTCOME_FILTERS.find((f) => f.value === value)?.outcomes ?? [];
}

/** How long a run took, or has been running; undefined before it started. */
export function runDurationMs(run: JobRun, nowMs: number): number | undefined {
	const started = maybeTsMs(run.startedAt);
	if (started === undefined) return undefined;
	return Math.max(0, (maybeTsMs(run.finishedAt) ?? nowMs) - started);
}

/** A time with its weekday: "Tue Dec 1, 02:00". */
export function weekdayDateTime(ms: number, pref: TimePreferences): string {
	return `${formatWeekdayDate(ms, pref).split(",")[0] ?? ""} ${formatDateTime(ms, false, false, pref)}`;
}

/** Whether a run still holds its job's single run slot. */
export function isActiveOutcome(outcome: JobRunOutcome): boolean {
	return outcome === JobRunOutcome.PENDING || outcome === JobRunOutcome.RUNNING;
}

const MISSED_REASONS: Partial<Record<JobMissedReason, string>> = {
	[JobMissedReason.CLUSTER_DOWN]: "The cluster was down",
	[JobMissedReason.STILL_RUNNING]: "The previous run was still going",
	[JobMissedReason.BACKLOG]: "Waiting to save finished runs",
	[JobMissedReason.SCHEDULE_CHANGED]: "The schedule changed",
};

/** The region to send Run now to: undefined runs every region the job runs in, which is what all of them selected means. */
export function runRegions(selected: readonly string[], all: readonly string[]): readonly string[] | undefined {
	return all.every((region) => selected.includes(region)) ? undefined : selected;
}

/** How long an attempt took: its own times when they differ, else the run's duration for a run of one attempt. */
export function attemptDurationMs(attempt: JobRunAttempt, run: JobRun, nowMs: number): number | undefined {
	const started = maybeTsMs(attempt.startedAt);
	const finished = maybeTsMs(attempt.finishedAt) ?? nowMs;
	if (started !== undefined && finished > started) return finished - started;
	return run.attempts.length === 1 ? runDurationMs(run, nowMs) : undefined;
}

/** How one attempt ended: running until it finishes, then by its exit code. */
export function attemptOutcome(attempt: JobRunAttempt): JobRunOutcome {
	if (attempt.finishedAt === undefined) return JobRunOutcome.RUNNING;
	return attempt.exitCode === 0 ? JobRunOutcome.SUCCEEDED : JobRunOutcome.FAILED;
}

// The pod reasons that say more than an exit code, in the console's words; the rest show nothing.
const ATTEMPT_END_REASONS: Partial<Record<string, string>> = {
	OOMKilled: PROBLEM_REASONS["out_of_memory"],
	OutOfmemory: PROBLEM_REASONS["unschedulable"],
	OutOfcpu: PROBLEM_REASONS["unschedulable"],
	OutOfpods: PROBLEM_REASONS["unschedulable"],
	"OutOfephemeral-storage": PROBLEM_REASONS["unschedulable"],
	Evicted: "Removed from its node",
	Terminated: "Removed from its node",
	NodeShutdown: "Removed from its node",
};

/** Why an attempt ended, when that says more than its exit code. */
export function attemptEndReason(attempt: JobRunAttempt): string | undefined {
	return ATTEMPT_END_REASONS[attempt.reason];
}

/** Why a missed run started no run. */
export function missedReasonLabel(reason: JobMissedReason): string {
	return MISSED_REASONS[reason] ?? "Unknown reason";
}

/** What started a run: the schedule, or a manual trigger with the person who pressed Run now; a missed run says why it started none, naming the run still going when it is known. */
export function triggerLabel(run: JobRun): string {
	if (run.blockedByRunId !== "") return `Run ${formatShortId(run.blockedByRunId)} was still going`;
	if (run.outcome === JobRunOutcome.MISSED) return missedReasonLabel(run.missedReason);
	if (run.trigger !== JobRunTrigger.MANUAL) return "Schedule";
	return run.requestedBy === undefined
		? "Manually triggered"
		: `Manually triggered by ${principalLabel(run.requestedBy)}`;
}

const LOG_MARGIN_MS = 60_000;

/** The time to read logs over: a minute before the start to a minute after the end, or now while running. */
export function logWindow(startedMs: number | undefined, finishedMs: number | undefined, nowMs: number) {
	return {
		from: (startedMs ?? nowMs) - LOG_MARGIN_MS,
		to: finishedMs === undefined ? nowMs : finishedMs + LOG_MARGIN_MS,
	};
}

/** The log query that selects every attempt of one run. */
export function runLogQuery(runId: string): string {
	return queryStr([{ key: "run", value: quoteValue(runId), neg: false }], "");
}
