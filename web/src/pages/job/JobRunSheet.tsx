import { useQuery } from "@connectrpc/connect-query";
import { ChevronDownIcon, ChevronUpIcon, PlayIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";
import { LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { type JobRun, type JobRunAttempt, JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { getJobRun } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { useHeldRead } from "@/hooks/useHeldError";
import { Button } from "@/components/design/Button";
import { DetailFact } from "@/components/design/DetailFact";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { ReasonNote } from "@/components/design/ReasonNote";
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { Skeleton } from "@/components/design/Skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { replicaOf } from "@/lib/replica";
import { formatClock, formatDateTime, formatDuration, maybeTsMs, msToTimestamp } from "@/lib/time";
import { useJobTimePreferences } from "./useJobTime";
import { ImageRef } from "@/components/design/ImageRef";
import { cn, formatShortId } from "@/lib/utils";
import { LevelBadge } from "@/pages/observability/format";
import { logLevel } from "@/pages/observability/query";

import { OutcomeBadge } from "./OutcomeBadge";
import {
	attemptDurationMs,
	attemptEndReason,
	attemptOutcome,
	isActiveOutcome,
	logWindow,
	missedReasonLabel,
	runDurationMs,
	triggerLabel,
	weekdayDateTime,
} from "./runs";

const ACTIVE_RUN_POLL_MS = 5_000;
const LOG_LINES = 200;

function AttemptLogs({
	workspaceId,
	environmentId,
	resourceId,
	attempt,
	number,
	run,
	nowMs,
}: {
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	attempt: JobRunAttempt;
	number: number;
	run: JobRun;
	nowMs: number;
}) {
	const pref = useJobTimePreferences();
	const { from, to } = logWindow(
		maybeTsMs(attempt.startedAt) ?? maybeTsMs(run.startedAt),
		maybeTsMs(attempt.finishedAt) ?? maybeTsMs(run.finishedAt),
		nowMs,
	);
	const logs = useQueryLogs({
		workspaceId,
		environmentId,
		resourceIds: [resourceId],
		spanMs: Math.max(to - from, 1),
		query: `run:${run.id} replica:${replicaOf(attempt.podName, run.jobName)}`,
		startTime: msToTimestamp(from),
		endTime: msToTimestamp(to),
		order: LogOrder.OLDEST_FIRST,
		limit: LOG_LINES,
	});
	return (
		<div
			aria-label={`Logs of attempt ${number.toString()}`}
			className="flex max-h-[360px] min-w-0 flex-col overflow-auto rounded-lg bg-panel p-3 font-mono text-[11.5px] leading-normal"
		>
			{logs.isLoading && <span className="text-fg3">Loading…</span>}
			{logs.error !== null && logs.entries.length === 0 && (
				<PartialError title="Couldn’t load logs" error={logs.error} onRetry={logs.refetch} />
			)}
			{!logs.isLoading && logs.entries.length === 0 && logs.error === null && (
				<span className="text-fg3">No logs for this attempt</span>
			)}
			{logs.entries.map((entry, i) => {
				const ms = maybeTsMs(entry.timestamp);
				return (
					<div
						key={`${String(ms)}-${i.toString()}`}
						className="grid grid-cols-[62px_72px_minmax(0,1fr)] items-baseline gap-2.5 py-[3px]"
					>
						<span className="text-fg3">{ms === undefined ? "" : formatClock(ms, false, pref)}</span>
						<span>
							<LevelBadge level={logLevel(entry.level)} />
						</span>
						<span className="[overflow-wrap:anywhere] whitespace-pre-wrap">{entry.body}</span>
					</div>
				);
			})}
			{logs.newerCursor !== "" && (
				<span className="pt-1 text-fg3">
					Showing the first {logs.entries.length.toString()} lines. Open in Logs for the rest.
				</span>
			)}
		</div>
	);
}

function RunBody({
	run,
	imageOf,
	timeZone,
	resourceId,
	workspaceId,
	environmentId,
	nowMs,
	canWrite,
	canceling,
	logsHref,
	onCancel,
	onOpenRun,
}: {
	run: JobRun;
	imageOf: (deploymentId: string) => string;
	/** The job's time zone; empty is UTC. */
	timeZone: string;
	resourceId: string;
	workspaceId: string;
	environmentId: string;
	nowMs: number;
	canWrite: boolean;
	canceling: boolean;
	logsHref: (runId: string, from: number, to: number) => string | undefined;
	onCancel: (runId: string) => void;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useJobTimePreferences();
	const [picked, setPicked] = useState<string | null>(null);
	const when = (ts: Parameters<typeof maybeTsMs>[0]) => {
		const ms = maybeTsMs(ts);
		return ms === undefined ? "—" : formatDateTime(ms, true, false, pref);
	};
	const duration = runDurationMs(run, nowMs);
	const finishedMs = maybeTsMs(run.finishedAt);
	const attempt = run.attempts.find((a) => a.podName === picked) ?? run.attempts.at(-1);
	const runWindow = logWindow(maybeTsMs(run.startedAt), maybeTsMs(run.finishedAt), nowMs);
	const href = logsHref(run.id, runWindow.from, runWindow.to);
	const image = imageOf(run.deploymentId);
	const started = maybeTsMs(run.startedAt);
	const failed = run.outcome === JobRunOutcome.FAILED || run.outcome === JobRunOutcome.TIMED_OUT;
	return (
		<SheetBody>
			{run.message !== "" && <ReasonNote reason={run.message} failed={failed} />}
			<dl className="m-0 shrink-0 text-[13px]">
				{run.outcome === JobRunOutcome.MISSED ? (
					<>
						<DetailFact term="Scheduled">{when(run.scheduledAt)}</DetailFact>
						<DetailFact term="Missed because">
							{missedReasonLabel(run.missedReason)}
							{run.blockedByRunId !== "" && (
								<>
									{", "}
									<Button
										variant="link"
										onClick={() => {
											onOpenRun(run.blockedByRunId);
										}}
									>
										Run {formatShortId(run.blockedByRunId)}
									</Button>
								</>
							)}
						</DetailFact>
					</>
				) : (
					<>
						<DetailFact term="Trigger">{triggerLabel(run)}</DetailFact>
						<DetailFact term="Started">
							{started === undefined
								? "—"
								: `${weekdayDateTime(started, pref)} (${timeZone === "" ? "UTC" : timeZone})`}
						</DetailFact>
						<DetailFact term="Finished">
							{finishedMs === undefined ? "—" : weekdayDateTime(finishedMs, pref)}
						</DetailFact>
						<DetailFact term="Duration">
							{duration === undefined ? "—" : formatDuration(duration, { seconds: true })}
						</DetailFact>
					</>
				)}
				<DetailFact term="Region">
					<span className="font-mono text-[12.5px]">{run.region}</span>
				</DetailFact>
				<DetailFact term="Image">
					<ImageRef image={image} />
				</DetailFact>
			</dl>
			{isActiveOutcome(run.outcome) && (
				<Button
					variant="outline"
					size="sm"
					className="self-start"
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
			<section className="flex flex-col gap-3">
				<h3 className="m-0 text-[13px] font-normal text-fg3">Attempts</h3>
				{run.attempts.length === 0 ? (
					<span className="text-[13px] text-fg3">No attempt has started for this run.</span>
				) : (
					<ul
						aria-label="Attempts"
						className="m-0 grid list-none grid-cols-[28px_minmax(max-content,1fr)_auto_minmax(0,auto)_minmax(72px,auto)] gap-x-3 overflow-hidden rounded-[10px] border border-line p-0"
					>
						{run.attempts.map((a, i) => {
							const took = attemptDurationMs(a, run, nowMs);
							const failedExit = a.exitCode !== undefined && a.exitCode !== 0;
							return (
								<li
									key={a.podName}
									className="col-span-full grid grid-cols-subgrid items-center border-b border-line px-3 py-2 text-[12.5px] last:border-b-0"
								>
									<span className="font-mono text-fg3">#{i + 1}</span>
									<span>
										<OutcomeBadge outcome={attemptOutcome(a)} />
									</span>
									<span className="font-mono text-[12px] text-fg2">
										{took === undefined ? "" : formatDuration(took, { seconds: true })}
									</span>
									<span className="text-right text-fg3">{attemptEndReason(a)}</span>
									<span className={cn("text-right font-mono text-[12px]", failedExit ? "text-bad-fg" : "text-fg3")}>
										{a.exitCode === undefined ? "—" : `exit ${a.exitCode.toString()}`}
									</span>
								</li>
							);
						})}
					</ul>
				)}
			</section>
			{attempt !== undefined && (
				<section className="flex flex-col gap-3">
					<div className="flex items-baseline justify-between gap-3">
						<h3 className="m-0 text-[13px] font-normal text-fg3">Logs</h3>
						{href !== undefined && (
							<Button variant="link" nativeButton={false} render={<Link to={href} />}>
								Open in Logs
							</Button>
						)}
					</div>
					{run.attempts.length > 1 && (
						<ToggleGroup
							variant="segmented"
							aria-label="Attempt"
							className="self-start"
							value={[attempt.podName]}
							onValueChange={(v: string[]) => {
								if (v[0] !== undefined) setPicked(v[0]);
							}}
						>
							{run.attempts.map((a, i) => (
								<ToggleGroupItem key={a.podName} value={a.podName}>
									Attempt {i + 1}
								</ToggleGroupItem>
							))}
						</ToggleGroup>
					)}
					<AttemptLogs
						key={attempt.podName}
						workspaceId={workspaceId}
						environmentId={environmentId}
						resourceId={resourceId}
						attempt={attempt}
						number={run.attempts.indexOf(attempt) + 1}
						run={run}
						nowMs={nowMs}
					/>
				</section>
			)}
		</SheetBody>
	);
}

/** One run of a job: its facts, attempts with how they ended and the logs of each attempt. */
export function JobRunSheet({
	runId,
	runIds,
	imageOf,
	timeZone,
	resourceId,
	workspaceId,
	environmentId,
	nowMs,
	canWrite,
	canceling,
	logsHref,
	onCancel,
	onOpenRun,
	onRunAgain,
	runBlocked,
	onClose,
}: {
	runId: string | null;
	/** The runs of the table, newest first, which the arrows step through. */
	runIds: readonly string[];
	/** The image a version runs; empty when unknown. */
	imageOf: (deploymentId: string) => string;
	timeZone: string;
	onRunAgain: () => void;
	/** Why no run can start; undefined when one can. */
	runBlocked: string | undefined;
	resourceId: string;
	workspaceId: string;
	environmentId: string;
	nowMs: number;
	canWrite: boolean;
	canceling: boolean;
	logsHref: (runId: string, from: number, to: number) => string | undefined;
	onCancel: (runId: string) => void;
	onOpenRun: (runId: string) => void;
	onClose: () => void;
}) {
	const query = useQuery(
		getJobRun,
		{ runId: runId ?? "" },
		{
			enabled: runId !== null,
			refetchInterval: (q) =>
				q.state.data?.run !== undefined && isActiveOutcome(q.state.data.run.outcome) ? ACTIVE_RUN_POLL_MS : false,
		},
	);
	const error = useHeldRead(query);
	const run = query.data?.run;
	const at = runId === null ? -1 : runIds.indexOf(runId);
	const newer = at > 0 ? runIds[at - 1] : undefined;
	const older = at !== -1 ? runIds[at + 1] : undefined;
	return (
		<Sheet
			open={runId !== null}
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<SheetContent size="wide">
				<SheetHeader className="flex-wrap gap-x-1 gap-y-2 pr-12">
					<div className="flex min-w-0 flex-auto flex-wrap items-center gap-2">
						<SheetTitle className="shrink-0 text-[20px] font-normal tracking-[-0.02em]">
							Run {runId === null ? "" : formatShortId(runId)}
						</SheetTitle>
						{run !== undefined && <OutcomeBadge outcome={run.outcome} attempts={run.attemptCount} />}
					</div>
					<div className="flex shrink-0 items-center gap-0.5">
						<Button
							variant="outline"
							size="sm"
							className="mr-0.5"
							disabled={!canWrite || runBlocked !== undefined}
							title={canWrite ? runBlocked : NEEDS_WRITE}
							onClick={onRunAgain}
						>
							<PlayIcon />
							Run again
						</Button>
						<Button
							variant="ghost"
							size="icon-sm"
							aria-label="Newer run"
							disabled={newer === undefined}
							onClick={() => {
								if (newer !== undefined) onOpenRun(newer);
							}}
						>
							<ChevronUpIcon />
						</Button>
						<Button
							variant="ghost"
							size="icon-sm"
							aria-label="Older run"
							disabled={older === undefined}
							onClick={() => {
								if (older !== undefined) onOpenRun(older);
							}}
						>
							<ChevronDownIcon />
						</Button>
					</div>
				</SheetHeader>
				{error !== null ? (
					<SheetBody>
						<ErrorState error={error} what="this run" rpc={getJobRun} onRetry={query.refetch} />
					</SheetBody>
				) : run === undefined ? (
					<SheetBody role="status" aria-label="Loading run">
						<Skeleton className="h-6 w-full" />
						<Skeleton className="h-40 w-full" />
					</SheetBody>
				) : (
					<RunBody
						run={run}
						resourceId={resourceId}
						workspaceId={workspaceId}
						environmentId={environmentId}
						nowMs={nowMs}
						canWrite={canWrite}
						canceling={canceling}
						logsHref={logsHref}
						onCancel={onCancel}
						imageOf={imageOf}
						timeZone={timeZone}
						onOpenRun={onOpenRun}
					/>
				)}
			</SheetContent>
		</Sheet>
	);
}
