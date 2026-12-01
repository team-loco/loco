import { CronRunOutcome, type CronRun } from "@gen/loco/deployment/v1/cron_pb";
import { ResourceStatus, type EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

import type { StatusStyle } from "@/components/design/StatusBadge";
import { maybeTsMs } from "@/lib/time";

/** What a cron job is doing now. A job that waits for its next time is scheduled. */
export type CronState = "running" | "failing" | "paused" | "scheduled";

export const CRON_STATE_STYLE: Record<CronState, StatusStyle> = {
	scheduled: { label: "Scheduled", glyph: "ok" },
	running: { label: "Running", glyph: "spin" },
	failing: { label: "Failing", glyph: "err" },
	paused: { label: "Paused", glyph: "paused" },
};

/** One region's cron status: the run going now, the newest finished run and the next time. */
export interface RegionCron {
	region: string;
	status: ResourceStatus;
	active: CronRun | undefined;
	last: CronRun | undefined;
	nextMs: number | undefined;
}

/** The cron status of each region of an environment, and the newest finished run and soonest next time over all of them. */
export function cronSnapshot(environment: EnvironmentStatus | undefined): {
	regions: RegionCron[];
	actives: CronRun[];
	last: CronRun | undefined;
	nextMs: number | undefined;
} {
	const regions = (environment?.regions ?? []).map((r) => ({
		region: r.region,
		status: r.status,
		active: r.cron?.activeRun,
		last: r.cron?.lastFinishedRun,
		nextMs: maybeTsMs(r.cron?.nextRunAt),
	}));
	const finished = (run: CronRun) => maybeTsMs(run.finishedAt) ?? 0;
	const lasts = regions.flatMap((r) => (r.last === undefined ? [] : [r.last]));
	const nexts = regions.flatMap((r) => (r.nextMs === undefined ? [] : [r.nextMs]));
	return {
		regions,
		actives: regions.flatMap((r) => (r.active === undefined ? [] : [r.active])),
		last: lasts.reduce<CronRun | undefined>(
			(a, r) => (a === undefined || finished(r) > finished(a) ? r : a),
			undefined,
		),
		nextMs: nexts.length === 0 ? undefined : Math.min(...nexts),
	};
}

/** The one status badge of a cron job: the run state, or the health when the run state can't say what is wrong. */
export function cronBadge(health: ResourceStatus | undefined, state: CronState): "run" | "health" | "none" {
	const runStateCovers =
		health === ResourceStatus.HEALTHY || health === ResourceStatus.DEGRADED || health === ResourceStatus.PAUSED;
	if (!runStateCovers) return "health";
	return state === "scheduled" ? "none" : "run";
}

export function cronState(paused: boolean, actives: readonly CronRun[], last: CronRun | undefined): CronState {
	if (paused) return "paused";
	if (actives.length > 0) return "running";
	if (last?.outcome === CronRunOutcome.FAILED || last?.outcome === CronRunOutcome.TIMED_OUT) return "failing";
	return "scheduled";
}
