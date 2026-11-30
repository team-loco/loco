import { useQuery } from "@connectrpc/connect-query";
import { ScrollTextIcon, XIcon } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";
import { LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { CronRunOutcome, type CronRun, type CronRunAttempt } from "@gen/loco/deployment/v1/cron_pb";
import { getCronRun } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { Button } from "@/components/design/Button";
import { CellText } from "@/components/design/DataTable";
import { ErrorState } from "@/components/design/ErrorState";
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { Skeleton } from "@/components/design/Skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { formatClock, formatDateTime, maybeTsMs, msToTimestamp } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { formatShortId } from "@/lib/utils";
import { LevelBadge } from "@/pages/observability/format";
import { logLevel } from "@/pages/observability/query";

import { OutcomeBadge } from "./OutcomeBadge";
import { durationLabel, isActiveOutcome, logWindow, missedReasonLabel, runDurationMs, triggerLabel } from "./runs";

const ACTIVE_RUN_POLL_MS = 5_000;
const LOG_LINES = 200;

function Fact({ term, children }: { term: string; children: React.ReactNode }) {
	return (
		<div className="grid grid-cols-[110px_minmax(0,1fr)] items-baseline gap-x-4 py-1.5">
			<dt className="text-fg3">{term}</dt>
			<dd className="m-0 min-w-0 [overflow-wrap:anywhere]">{children}</dd>
		</div>
	);
}

function AttemptLogs({
	workspaceId,
	environmentId,
	resourceId,
	attempt,
	run,
	nowMs,
}: {
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	attempt: CronRunAttempt;
	run: CronRun;
	nowMs: number;
}) {
	const pref = useTimePreferences();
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
		query: `@replica:${attempt.podName}`,
		startTime: msToTimestamp(from),
		endTime: msToTimestamp(to),
		order: LogOrder.OLDEST_FIRST,
		limit: LOG_LINES,
	});
	return (
		<div
			aria-label={`Logs of ${attempt.podName}`}
			className="flex max-h-[360px] min-w-0 flex-col overflow-auto rounded-lg bg-panel p-3 font-mono text-[11.5px] leading-normal"
		>
			{logs.isLoading && <span className="text-fg3">Loading…</span>}
			{!logs.isLoading && logs.entries.length === 0 && (
				<span className="text-fg3">{logs.error === null ? "No logs for this attempt" : "Failed to load logs"}</span>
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
		</div>
	);
}

function RunBody({
	run,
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
	run: CronRun;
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
	const pref = useTimePreferences();
	const [picked, setPicked] = useState<string | null>(null);
	const when = (ts: Parameters<typeof maybeTsMs>[0]) => {
		const ms = maybeTsMs(ts);
		return ms === undefined ? "—" : formatDateTime(ms, true, false, pref);
	};
	const duration = runDurationMs(run, nowMs);
	const attempt = run.attempts.find((a) => a.podName === picked) ?? run.attempts.at(-1);
	const runWindow = logWindow(maybeTsMs(run.startedAt), maybeTsMs(run.finishedAt), nowMs);
	const href = logsHref(run.id, runWindow.from, runWindow.to);
	return (
		<SheetBody>
			<dl className="m-0 shrink-0 text-[13px]">
				<Fact term="Result">
					<OutcomeBadge outcome={run.outcome} />
				</Fact>
				{run.message !== "" && <Fact term="Message">{run.message}</Fact>}
				<Fact term="Region">
					<span className="font-mono text-[12.5px]">{run.region}</span>
				</Fact>
				{run.outcome === CronRunOutcome.MISSED ? (
					<Fact term="Missed because">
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
					</Fact>
				) : (
					<Fact term="Started by">{triggerLabel(run)}</Fact>
				)}
				<Fact term="Scheduled">{when(run.scheduledAt)}</Fact>
				<Fact term="Started">{when(run.startedAt)}</Fact>
				<Fact term="Finished">{when(run.finishedAt)}</Fact>
				<Fact term="Duration">{duration === undefined ? "—" : durationLabel(duration)}</Fact>
				<Fact term="Version">
					<span className="font-mono text-[12.5px]">{formatShortId(run.deploymentId)}</span>
				</Fact>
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
				<h3 className="m-0 text-[14px] font-medium tracking-[-0.01em]">Attempts</h3>
				{run.attempts.length === 0 ? (
					<span className="text-[13px] text-fg3">No pod has started for this run.</span>
				) : (
					<ul
						aria-label="Attempts"
						className="m-0 flex list-none flex-col overflow-hidden rounded-[10px] border border-line p-0"
					>
						{run.attempts.map((a, i) => {
							const started = maybeTsMs(a.startedAt);
							const finished = maybeTsMs(a.finishedAt);
							return (
								<li
									key={a.podName}
									className="grid grid-cols-[28px_minmax(0,1fr)_auto] items-baseline gap-x-3 border-b border-line px-3 py-2 text-[12.5px] last:border-b-0"
								>
									<span className="font-mono text-fg3">#{i + 1}</span>
									<span className="flex min-w-0 flex-col gap-0.5">
										<CellText text={a.podName} className="font-mono text-[12px]" />
										<span className="text-fg3">
											{a.reason === "" ? "Running" : a.reason}
											{started !== undefined && `, ${durationLabel((finished ?? nowMs) - started)}`}
										</span>
									</span>
									<span className="font-mono text-[12px]">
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
					<h3 className="m-0 text-[14px] font-medium tracking-[-0.01em]">Logs</h3>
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
						run={run}
						nowMs={nowMs}
					/>
					{href !== undefined && (
						<Button variant="outline" size="sm" className="self-start" nativeButton={false} render={<Link to={href} />}>
							<ScrollTextIcon />
							Open in Logs
						</Button>
					)}
				</section>
			)}
		</SheetBody>
	);
}

/** The run's Job, or why it has none. */
function sheetDescription(run: CronRun | undefined): string {
	if (run?.outcome === CronRunOutcome.MISSED) return "Started no run";
	return run?.jobName === undefined || run.jobName === "" ? "Waiting for its cluster" : run.jobName;
}

/** One run of a cron job: its facts, attempts with exit codes and the logs of each attempt. */
export function CronRunSheet({
	runId,
	resourceId,
	workspaceId,
	environmentId,
	nowMs,
	canWrite,
	canceling,
	logsHref,
	onCancel,
	onOpenRun,
	onClose,
}: {
	runId: string | null;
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
		getCronRun,
		{ runId: runId ?? "" },
		{
			enabled: runId !== null,
			refetchInterval: (q) =>
				q.state.data?.run !== undefined && isActiveOutcome(q.state.data.run.outcome) ? ACTIVE_RUN_POLL_MS : false,
		},
	);
	const run = query.data?.run;
	return (
		<Sheet
			open={runId !== null}
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<SheetContent size="wide">
				<SheetHeader className="items-start pr-4">
					<div className="flex min-w-0 flex-1 flex-col gap-1.5">
						<SheetTitle className="truncate text-[20px] font-normal tracking-[-0.02em]">
							Run {runId === null ? "" : formatShortId(runId)}
						</SheetTitle>
						<SheetDescription className="truncate font-mono text-[12px] text-fg3">
							{sheetDescription(run)}
						</SheetDescription>
					</div>
				</SheetHeader>
				{query.error !== null ? (
					<SheetBody>
						<ErrorState error={query.error} what="this run" rpc={getCronRun} onRetry={query.refetch} />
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
						onOpenRun={onOpenRun}
					/>
				)}
			</SheetContent>
		</Sheet>
	);
}
