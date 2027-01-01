import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceType, type RegionStatus, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { ROLLOUT_STYLE, resourceStatusStyle, type StatusStyle } from "@/components/design/StatusBadge";
import { configuredJob, isManualJob } from "@/lib/job";
import { environmentStatus, rolloutState } from "@/lib/resource-status";
import { volumeState } from "@/lib/volume";
import { JOB_STATE_STYLE, jobBadge, jobSnapshot, jobState } from "@/pages/job/state";

const BEING_DELETED: StatusStyle = { label: "Being deleted", glyph: "warn" };

/** Whether a status says something is wrong. */
export function isTrouble({ glyph }: StatusStyle): boolean {
	return glyph === "err" || glyph === "warn";
}

/** A status with the environment's regions that give it; a job's run state belongs to no region. */
function statusAndCause(resource: Resource, environmentId: string, lastRun: JobRun | undefined) {
	if (volumeState(resource, environmentId)?.deleteAfter !== undefined)
		return { style: BEING_DELETED, behind: [], regions: [] };
	const environment = environmentStatus(resource, environmentId);
	if (environment === undefined) return undefined;
	const { regions } = environment;
	const from = (style: StatusStyle, behind: readonly RegionStatus[]) => ({
		style,
		behind,
		regions,
	});
	if (resource.type === ResourceType.JOB) {
		const job = configuredJob(resource, environmentId);
		const schedule = job?.schedule ?? "";
		const { actives, last } = jobSnapshot(environment);
		const state = jobState(job?.paused === true && !isManualJob(schedule), actives, lastRun ?? last, schedule);
		if (jobBadge(environment.status, state, schedule) !== "health") return from(JOB_STATE_STYLE[state], []);
	}
	const rollout = rolloutState(regions);
	if (rollout === undefined)
		return from(
			resourceStatusStyle(environment.status),
			regions.filter((region) => isTrouble(resourceStatusStyle(region.status))),
		);
	const { short, glyph } = ROLLOUT_STYLE[rollout];
	return from(
		{ label: short, glyph },
		regions.filter((region) => rolloutState([region]) === rollout),
	);
}

/**
 * The status a list of resources shows for one in an environment; undefined when the environment has none. A job
 * shows its run state unless its health says more; lastRun is its newest finished run, when the caller has one.
 */
export function rowStatus(resource: Resource, environmentId: string, lastRun?: JobRun): StatusStyle | undefined {
	return statusAndCause(resource, environmentId, lastRun)?.style;
}

/** The regions behind the problem rowStatus shows, when it is some of them and not all. */
export function troubledRegions(resource: Resource, environmentId: string, lastRun?: JobRun): string[] {
	const status = statusAndCause(resource, environmentId, lastRun);
	if (status === undefined || !isTrouble(status.style) || status.behind.length === status.regions.length) return [];
	return status.behind.map(({ region }) => region).toSorted();
}
