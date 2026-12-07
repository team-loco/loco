import { XIcon } from "lucide-react";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { formatDuration, formatRelative, maybeTsMs, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { runDurationMs } from "./runs";

/** The one sentence of the failed-run banner. */
export function failedSentence(run: JobRun, nowMs: number, pref: TimePreferences): string {
	const finished = maybeTsMs(run.finishedAt);
	const when = finished === undefined ? "" : ` ${formatRelative(finished, nowMs, pref)}`;
	const code = run.exitCode === undefined ? "" : ` with exit code ${run.exitCode.toString()}`;
	const attempts = run.attemptCount > 1 ? ` after ${run.attemptCount.toString()} attempts` : "";
	return `Last run failed${when}${code}${attempts}`;
}

/** The one sentence of the running-run banner; the region is named for a job in several regions. */
function runningSentence(run: JobRun, nowMs: number, showRegion: boolean): string {
	const elapsed = runDurationMs(run, nowMs);
	const region = showRegion ? ` in ${run.region}` : "";
	return elapsed === undefined
		? `Waiting to start${region}`
		: `Running for ${formatDuration(elapsed, { seconds: true })}${region}`;
}

/** A one-line banner for the run that failed last, or a run going now, with its actions. */
export function JobIncident({
	run,
	kind,
	showRegion,
	nowMs,
	canWrite,
	canceling,
	onOpenRun,
	onCancel,
}: {
	run: JobRun;
	kind: "failed" | "running";
	/** Names the run's region, for a job in several regions. */
	showRegion: boolean;
	nowMs: number;
	canWrite: boolean;
	canceling: boolean;
	onOpenRun: (runId: string) => void;
	onCancel: (runId: string) => void;
}) {
	const timePref = useTimePreferences();
	const failed = kind === "failed";
	return (
		<Notice
			tone={failed ? "bad" : "info"}
			role="status"
			className="[&_[data-slot=notice-icon]]:self-center"
			action={
				<>
					{!failed && (
						<Button
							variant="outline"
							size="sm"
							className="text-bad-fg"
							disabled={!canWrite || canceling}
							title={canWrite ? undefined : NEEDS_WRITE}
							onClick={() => {
								onCancel(run.id);
							}}
						>
							<XIcon />
							Cancel run
						</Button>
					)}
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							onOpenRun(run.id);
						}}
					>
						Run details
					</Button>
				</>
			}
		>
			<span data-slot={failed ? "job-failed" : "job-running"}>
				{failed ? failedSentence(run, nowMs, timePref) : runningSentence(run, nowMs, showRegion)}
			</span>
		</Notice>
	);
}
