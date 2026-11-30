import { CronRunOutcome, type CronRun } from "@gen/loco/deployment/v1/cron_pb";
import type { EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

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

/** The run going now, the newest finished run and the soonest next time over every region of an environment. */
export function cronSnapshot(environment: EnvironmentStatus | undefined): {
	active: CronRun | undefined;
	last: CronRun | undefined;
	nextMs: number | undefined;
} {
	const crons = (environment?.regions ?? []).flatMap((r) => (r.cron === undefined ? [] : [r.cron]));
	const finished = (run: CronRun) => maybeTsMs(run.finishedAt) ?? 0;
	let last: CronRun | undefined;
	for (const cron of crons) {
		const run = cron.lastFinishedRun;
		if (run !== undefined && (last === undefined || finished(run) > finished(last))) last = run;
	}
	const nexts = crons.flatMap((c) => {
		const ms = maybeTsMs(c.nextRunAt);
		return ms === undefined ? [] : [ms];
	});
	return {
		active: crons.map((c) => c.activeRun).find((r) => r !== undefined),
		last,
		nextMs: nexts.length === 0 ? undefined : Math.min(...nexts),
	};
}

export function cronState(paused: boolean, active: CronRun | undefined, last: CronRun | undefined): CronState {
	if (paused) return "paused";
	if (active !== undefined) return "running";
	if (last?.outcome === CronRunOutcome.FAILED || last?.outcome === CronRunOutcome.TIMED_OUT) return "failing";
	return "scheduled";
}
