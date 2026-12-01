import { ArrowRightIcon, XIcon } from "lucide-react";
import { Link } from "react-router";
import type { CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { maybeTsMs } from "@/lib/time";

import { durationLabel, relativeLabel, runDurationMs } from "./runs";

/** The one sentence of the failed-run banner. */
export function failedSentence(run: CronRun, nowMs: number): string {
	const finished = maybeTsMs(run.finishedAt);
	const when = finished === undefined ? "" : ` ${relativeLabel(finished, nowMs)}`;
	const code = run.exitCode === undefined ? "" : ` with exit code ${run.exitCode.toString()}`;
	const attempts = run.attemptCount > 1 ? ` after ${run.attemptCount.toString()} attempts` : "";
	return `Last run failed${when}${code}${attempts}`;
}

/** The one sentence of the running-run banner; the region is named for a job in several regions. */
export function runningSentence(run: CronRun, nowMs: number, showRegion: boolean): string {
	const elapsed = runDurationMs(run, nowMs);
	const region = showRegion ? ` in ${run.region}` : "";
	return elapsed === undefined ? `Waiting to start${region}` : `Running for ${durationLabel(elapsed)}${region}`;
}

/** A one-line banner for the run that failed last, or a run going now, with its actions. */
export function CronIncident({
	run,
	kind,
	showRegion,
	nowMs,
	canWrite,
	canceling,
	logsHref,
	onOpenRun,
	onCancel,
}: {
	run: CronRun;
	kind: "failed" | "running";
	/** Names the run's region, for a job in several regions. */
	showRegion: boolean;
	nowMs: number;
	canWrite: boolean;
	canceling: boolean;
	logsHref: string | undefined;
	onOpenRun: (runId: string) => void;
	onCancel: (runId: string) => void;
}) {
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
					{logsHref !== undefined && (
						<Button variant="outline" size="sm" nativeButton={false} render={<Link to={logsHref} />}>
							Open in Logs
							<ArrowRightIcon />
						</Button>
					)}
				</>
			}
		>
			<span data-slot={failed ? "cron-failed" : "cron-running"}>
				{failed ? failedSentence(run, nowMs) : runningSentence(run, nowMs, showRegion)}
			</span>
		</Notice>
	);
}
