import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { ROLLOUT_STYLE, resourceStatusStyle, type StatusStyle } from "@/components/design/StatusBadge";
import { configuredJob, isManualJob } from "@/lib/job";
import { environmentStatus, rolloutState } from "@/lib/resource-status";
import { JOB_STATE_STYLE, jobBadge, jobSnapshot, jobState } from "@/pages/job/state";

/**
 * The status a list of resources shows for one in an environment; undefined when the environment has none. A job
 * shows its run state unless its health says more; lastRun is its newest finished run, when the caller has one.
 */
export function rowStatus(resource: Resource, environmentId: string, lastRun?: JobRun): StatusStyle | undefined {
	const environment = environmentStatus(resource, environmentId);
	if (environment === undefined) return undefined;
	if (resource.type === ResourceType.JOB) {
		const job = configuredJob(resource, environmentId);
		const schedule = job?.schedule ?? "";
		const { actives, last } = jobSnapshot(environment);
		const state = jobState(job?.paused === true && !isManualJob(schedule), actives, lastRun ?? last, schedule);
		if (jobBadge(environment.status, state, schedule) !== "health") return JOB_STATE_STYLE[state];
	}
	const rollout = rolloutState(environment.regions);
	if (rollout === undefined) return resourceStatusStyle(environment.status);
	const { short, glyph } = ROLLOUT_STYLE[rollout];
	return { label: short, glyph };
}
