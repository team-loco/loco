import { isManualJob } from "@/lib/job";
import { JobRunOutcome, type JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceStatus, type EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

import type { StatusStyle } from "@/components/design/StatusBadge";
import { maybeTsMs } from "@/lib/time";

/** What a job is doing now. A job that waits for its next time is scheduled. */
export type JobState = "running" | "failing" | "paused" | "scheduled" | "manual";

export const JOB_STATE_STYLE: Record<JobState, StatusStyle> = {
	manual: { label: "Manual", glyph: "ok" },
	scheduled: { label: "Scheduled", glyph: "ok" },
	running: { label: "Running", glyph: "spin" },
	failing: { label: "Failing", glyph: "err" },
	paused: { label: "Paused", glyph: "paused" },
};

/** One region's job status: the run going now, the newest finished run and the next time. */
export interface RegionJob {
	region: string;
	status: ResourceStatus;
	active: JobRun | undefined;
	last: JobRun | undefined;
	nextMs: number | undefined;
}

/** The job status of each region of an environment, and the newest finished run and soonest next time over all of them. */
export function jobSnapshot(environment: EnvironmentStatus | undefined): {
	regions: RegionJob[];
	actives: JobRun[];
	last: JobRun | undefined;
	nextMs: number | undefined;
} {
	const regions = (environment?.regions ?? []).map((r) => ({
		region: r.region,
		status: r.status,
		active: r.job?.activeRun,
		last: r.job?.lastFinishedRun,
		nextMs: maybeTsMs(r.job?.nextRunAt),
	}));
	const finished = (run: JobRun) => maybeTsMs(run.finishedAt) ?? 0;
	const lasts = regions.flatMap((r) => (r.last === undefined ? [] : [r.last]));
	const nexts = regions.flatMap((r) => (r.nextMs === undefined ? [] : [r.nextMs]));
	return {
		regions,
		actives: regions.flatMap((r) => (r.active === undefined ? [] : [r.active])),
		last: lasts.reduce<JobRun | undefined>((a, r) => (a === undefined || finished(r) > finished(a) ? r : a), undefined),
		nextMs: nexts.length === 0 ? undefined : Math.min(...nexts),
	};
}

/** The run state that already says what a health that is not Healthy means. */
const HEALTH_SAID_BY: Partial<Record<ResourceStatus, JobState>> = {
	[ResourceStatus.DEGRADED]: "failing",
	[ResourceStatus.PAUSED]: "paused",
};

/** The one status badge of a job: the run state when it says what the health says, the health otherwise. A healthy job shows the run state once it is not waiting for its next time. */
export function jobBadge(
	health: ResourceStatus | undefined,
	state: JobState,
	schedule: string,
): "run" | "health" | "none" {
	if (isManualJob(schedule) && health === ResourceStatus.PAUSED) return "run";
	if (health === ResourceStatus.HEALTHY) return state === "scheduled" ? "none" : "run";
	return health !== undefined && HEALTH_SAID_BY[health] === state ? "run" : "health";
}

export function jobState(
	paused: boolean,
	actives: readonly JobRun[],
	last: JobRun | undefined,
	schedule: string,
): JobState {
	const manual = isManualJob(schedule);
	if (!manual && paused) return "paused";
	if (actives.length > 0) return "running";
	if (last?.outcome === JobRunOutcome.FAILED || last?.outcome === JobRunOutcome.TIMED_OUT) return "failing";
	return manual ? "manual" : "scheduled";
}
