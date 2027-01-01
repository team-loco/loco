import { cn } from "@/lib/utils";
import { PauseIcon } from "lucide-react";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";

import { Notice } from "@/components/design/Notice";
import { Button } from "@/components/design/Button";
import { ImageRef } from "@/components/design/ImageRef";
import { MULTI_REGION_NOTE, describeSchedule, isManualJob } from "@/lib/job";
import { runsInSeveralRegions } from "@/lib/job-form";
import { formatDuration, formatRelative, maybeTsMs } from "@/lib/time";
import { useJobTimePreferences } from "./useJobTime";

import { ReasonTooltip } from "@/components/design/ReasonTooltip";
import { OutcomeBadge } from "./OutcomeBadge";
import { runDurationMs, weekdayDateTime } from "./runs";

const THEN_COUNT = 2;

function Label({ children }: { children: React.ReactNode }) {
	return <span className="text-[12.5px] text-fg3">{children}</span>;
}

function Detail({ term, children }: { term: string; children: React.ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-1">
			<dt className="text-[12.5px] text-fg3">{term}</dt>
			<dd className="m-0 min-w-0 [overflow-wrap:anywhere]">{children}</dd>
		</div>
	);
}

/** When the job runs, its regions, the next times and the last run. */
export function JobSchedule({
	schedule,
	timeZone,
	image,
	command,
	regions,
	paused,
	last,
	upcoming,
	nowMs,
	onChange,
	onOpenRun,
}: {
	schedule: string;
	/** The IANA zone the schedule is read in. */
	timeZone: string;
	/** The full reference of the image the job runs. */
	image: string;
	/** The start command in one line; empty when the image's own applies. */
	command: string;
	/** The regions the job is set to run in. */
	regions: readonly string[];
	paused: boolean;
	last: JobRun | undefined;
	/** The scheduled times after now, soonest first. */
	upcoming: readonly number[];
	nowMs: number;
	/** Absent where the schedule cannot be changed here. */
	onChange: (() => void) | undefined;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useJobTimePreferences();
	const plain = describeSchedule(schedule);
	const [nextMs, ...later] = upcoming;
	const when = (ms: number) => weekdayDateTime(ms, pref);
	const lastEnd = last === undefined ? undefined : maybeTsMs(last.finishedAt);
	const lastDuration = last === undefined ? undefined : runDurationMs(last, nowMs);
	return (
		<section
			data-slot="job-schedule"
			aria-labelledby="job-schedule-title"
			className={cn(
				"grid min-w-0 overflow-hidden rounded-card bg-panel",
				isManualJob(schedule) && "grid-cols-1",
				!isManualJob(schedule) && "grid-cols-[minmax(0,1fr)_minmax(260px,340px)] max-[900px]:grid-cols-1",
			)}
		>
			<div className="flex min-w-0 flex-col gap-3 px-[22px] pt-[18px] pb-[22px]">
				<div className="flex items-center justify-between">
					<span id="job-schedule-title" className="text-[12.5px] text-fg3">
						Schedule
					</span>
					{onChange !== undefined && (
						<Button variant="link" onClick={onChange}>
							Change
						</Button>
					)}
				</div>
				<div className="grid grid-cols-[minmax(0,1fr)_auto] items-start gap-6 max-[700px]:grid-cols-1">
					<div className="flex min-w-0 flex-col gap-3">
						<div className="text-[26px] leading-[1.2] font-normal tracking-[-0.02em]">
							{plain === schedule ? "Custom schedule" : plain}
						</div>
						{!isManualJob(schedule) && (
							<div className="flex flex-wrap gap-1.5">
								<span
									data-slot="job-chip"
									className="inline-flex h-6 items-center rounded-md bg-background px-[9px] font-mono text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line)]"
								>
									{schedule}
								</span>
								<span
									data-slot="job-chip"
									className="inline-flex h-6 items-center rounded-md bg-background px-[9px] text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line)]"
								>
									{timeZone}
								</span>
							</div>
						)}
					</div>
					{last !== undefined && (
						<ReasonTooltip
							reason={last.message}
							trigger={
								<button
									type="button"
									data-slot="job-last-run"
									className="flex min-w-[220px] cursor-pointer flex-col items-start gap-1.5 rounded-lg border-0 bg-background px-3.5 py-3 text-left shadow-[inset_0_0_0_1px_var(--line)] hover:shadow-[inset_0_0_0_1px_var(--line2)]"
									onClick={() => {
										onOpenRun(last.id);
									}}
								>
									<Label>Last run</Label>
									<span className="flex items-center gap-2.5">
										<OutcomeBadge outcome={last.outcome} attempts={last.attemptCount} />
										{lastDuration !== undefined && (
											<span className="font-mono text-[13px] text-fg2">
												{formatDuration(lastDuration, { seconds: true })}
											</span>
										)}
									</span>
									{lastEnd !== undefined && (
										<span className="text-[12.5px] text-fg3">
											{when(lastEnd)}, {formatRelative(lastEnd, nowMs, { precise: true, past: true })}
										</span>
									)}
								</button>
							}
						/>
					)}
				</div>
				<dl className="m-0 mt-auto flex flex-wrap gap-x-8 gap-y-2 border-t border-line pt-4 text-[13px]">
					<Detail term="Region">
						<span className="font-mono">{regions.join(", ") || "—"}</span>
					</Detail>
					<Detail term="Image">
						<ImageRef image={image} />
					</Detail>
					{command !== "" && (
						<Detail term="Start command">
							<code className="rounded-[4px] bg-background px-1.5 py-px font-mono text-[12.5px]">{command}</code>
						</Detail>
					)}
				</dl>
				{runsInSeveralRegions(regions) && (
					<Notice tone="warn" title="This job runs once per region">
						{MULTI_REGION_NOTE}
					</Notice>
				)}
			</div>
			{!isManualJob(schedule) && (
				<div
					data-slot="job-next"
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
								<span className="text-[12.5px] text-fg3">{formatRelative(nextMs, nowMs, { precise: true })}</span>
							</div>
							{later.length > 0 && (
								<div className="mt-1 flex flex-col border-t border-line pt-2.5" data-slot="job-then">
									<Label>Then</Label>
									{later.slice(0, THEN_COUNT).map((t) => (
										<div key={t} className="flex h-[26px] items-center justify-between gap-2.5 text-[12.5px]">
											<span className="font-mono">{when(t)}</span>
											<span className="text-fg3">{formatRelative(t, nowMs, { precise: true })}</span>
										</div>
									))}
								</div>
							)}
						</>
					)}
				</div>
			)}
		</section>
	);
}
