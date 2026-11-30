import { PauseIcon } from "lucide-react";
import type { CronRun } from "@gen/loco/deployment/v1/cron_pb";
import type { CronDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import type { CronSpec } from "@gen/loco/resource/v1/resource_pb";

import { Notice } from "@/components/design/Notice";
import { Button } from "@/components/design/Button";
import { MULTI_REGION_NOTE, describeSchedule } from "@/lib/cron";
import { nextRuns } from "@/lib/cron-times";
import { runsInSeveralRegions } from "@/lib/cron-form";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";

import { OutcomeBadge } from "./OutcomeBadge";
import { durationLabel, relativeLabel, runDurationMs } from "./runs";

const THEN_COUNT = 2;

function Label({ children }: { children: React.ReactNode }) {
	return <span className="text-[12.5px] text-fg3">{children}</span>;
}

/** When the job runs, its regions, the next times and the last run. */
export function CronSchedule({
	config,
	version,
	paused,
	last,
	nextMs,
	nowMs,
	onChange,
	onOpenRun,
}: {
	config: CronSpec | undefined;
	version: CronDeploymentSpec | undefined;
	paused: boolean;
	last: CronRun | undefined;
	nextMs: number | undefined;
	nowMs: number;
	onChange: () => void;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	const schedule = config?.schedule ?? version?.schedule ?? "";
	const timeZone = (config?.timeZone ?? version?.timeZone ?? "") || "UTC";
	const plain = describeSchedule(schedule);
	const configured = Object.entries(config?.regions ?? {})
		.filter(([, target]) => target.enabled)
		.map(([name]) => name);
	const upcoming = paused || nextMs === undefined ? [] : nextRuns(schedule, timeZone, nextMs, THEN_COUNT);
	const when = (ms: number) => formatDateTime(ms, false, false, pref);
	const lastEnd = last === undefined ? undefined : maybeTsMs(last.finishedAt);
	const lastDuration = last === undefined ? undefined : runDurationMs(last, nowMs);
	return (
		<section
			data-slot="cron-schedule"
			aria-labelledby="cron-schedule-title"
			className="grid min-w-0 grid-cols-[minmax(0,1fr)_minmax(260px,340px)] overflow-hidden rounded-card bg-panel max-[900px]:grid-cols-1"
		>
			<div className="flex min-w-0 flex-col gap-3 px-[22px] pt-[18px] pb-[22px]">
				<div className="flex items-center justify-between">
					<span id="cron-schedule-title" className="text-[12.5px] text-fg3">
						Schedule
					</span>
					<Button variant="link" onClick={onChange}>
						Change
					</Button>
				</div>
				<div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-6 max-[700px]:grid-cols-1">
					<div className="flex min-w-0 flex-col gap-3">
						<div className="text-[26px] leading-[1.2] font-normal tracking-[-0.02em]">
							{plain === schedule ? "Custom schedule" : plain}
						</div>
						<div className="flex flex-wrap gap-1.5">
							<span
								data-slot="cron-chip"
								className="inline-flex h-6 items-center rounded-md bg-background px-[9px] font-mono text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line)]"
							>
								{schedule}
							</span>
							<span
								data-slot="cron-chip"
								className="inline-flex h-6 items-center rounded-md bg-background px-[9px] text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line)]"
							>
								{timeZone}
							</span>
						</div>
					</div>
					{last !== undefined && (
						<button
							type="button"
							data-slot="cron-last-run"
							className="flex min-w-[220px] cursor-pointer flex-col items-start gap-1.5 rounded-lg border-0 bg-background px-3.5 py-3 text-left shadow-[inset_0_0_0_1px_var(--line)] hover:shadow-[inset_0_0_0_1px_var(--line2)]"
							onClick={() => {
								onOpenRun(last.id);
							}}
						>
							<Label>Last run</Label>
							<span className="flex items-center gap-2.5">
								<OutcomeBadge outcome={last.outcome} />
								{lastDuration !== undefined && (
									<span className="font-mono text-[13px] text-fg2">{durationLabel(lastDuration)}</span>
								)}
							</span>
							{lastEnd !== undefined && <span className="text-[12.5px] text-fg3">{relativeLabel(lastEnd, nowMs)}</span>}
						</button>
					)}
				</div>
				{runsInSeveralRegions(configured) && (
					<Notice tone="warn" title="This job runs once per region">
						{MULTI_REGION_NOTE}
					</Notice>
				)}
			</div>
			<div
				data-slot="cron-next"
				className="flex min-w-0 flex-col gap-2.5 border-l border-line bg-[color-mix(in_oklch,var(--panel)_45%,var(--bg))] px-[22px] pt-[18px] pb-5 max-[900px]:border-t max-[900px]:border-l-0"
			>
				<Label>Next run</Label>
				{paused ? (
					<div className="flex flex-col gap-0.5">
						<span className="flex items-center gap-1.5 text-[20px] text-fg3">
							<PauseIcon className="size-4" />
							Paused
						</span>
						<span className="text-[12.5px] text-fg3">Resume the schedule to plan runs again.</span>
					</div>
				) : nextMs === undefined ? (
					<span className="text-[13px] text-fg3">No time reported yet.</span>
				) : (
					<>
						<div className="flex flex-col gap-0.5">
							<span className="font-mono text-[20px] tracking-[-0.01em]">{when(nextMs)}</span>
							<span className="text-[12.5px] text-fg3">{relativeLabel(nextMs, nowMs)}</span>
						</div>
						{upcoming.length > 0 && (
							<div className="mt-1 flex flex-col border-t border-line pt-2.5" data-slot="cron-then">
								<Label>Then</Label>
								{upcoming.map((t) => (
									<div key={t} className="flex h-[26px] items-center justify-between gap-2.5 text-[12.5px]">
										<span className="font-mono">{when(t)}</span>
										<span className="text-fg3">{relativeLabel(t, nowMs)}</span>
									</div>
								))}
							</div>
						)}
					</>
				)}
			</div>
		</section>
	);
}
