import { ArrowRightIcon, XIcon } from "lucide-react";
import { Link } from "react-router";
import { LogOrder } from "@gen/loco/observability/v1/observability_pb";
import type { CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { Button } from "@/components/design/Button";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { formatClock, formatDateTime, maybeTsMs, msToTimestamp } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { formatShortId } from "@/lib/utils";
import { LevelBadge } from "@/pages/observability/format";
import { logLevel } from "@/pages/observability/query";

import { durationLabel, logWindow, relativeLabel, runDurationMs, runLogQuery, triggerLabel } from "./runs";

const LOG_LINES = 5;

function RunLogs({
	run,
	workspaceId,
	environmentId,
	resourceId,
	nowMs,
}: {
	run: CronRun;
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	nowMs: number;
}) {
	const pref = useTimePreferences();
	const { from, to } = logWindow(maybeTsMs(run.startedAt), maybeTsMs(run.finishedAt), nowMs);
	const logs = useQueryLogs({
		workspaceId,
		environmentId,
		resourceIds: [resourceId],
		spanMs: Math.max(to - from, 1),
		query: runLogQuery(run.id),
		startTime: msToTimestamp(from),
		endTime: msToTimestamp(to),
		order: LogOrder.NEWEST_FIRST,
		limit: LOG_LINES,
	});
	const entries = logs.entries.toReversed();
	return (
		<div
			data-slot="cron-incident-logs"
			aria-label="Latest logs of the run"
			className="flex min-w-0 flex-col rounded-lg bg-background py-2.5 font-mono text-[11.5px] leading-normal shadow-[0_0_0_1px_var(--line)]"
		>
			{logs.isLoading && <span className="px-3 text-fg3">Loading…</span>}
			{!logs.isLoading && entries.length === 0 && (
				<span className="px-3 text-fg3">{logs.error === null ? "No logs for this run" : "Failed to load logs"}</span>
			)}
			{entries.map((entry, i) => {
				const ms = maybeTsMs(entry.timestamp);
				return (
					<div
						key={`${String(ms)}-${i.toString()}`}
						className="grid grid-cols-[max-content_72px_minmax(0,1fr)] items-center gap-x-3.5 px-3 py-[3px]"
					>
						<span className="whitespace-nowrap text-fg3">{ms === undefined ? "" : formatClock(ms, false, pref)}</span>
						<span>
							<LevelBadge level={logLevel(entry.level)} />
						</span>
						<span className="min-w-0 [overflow-wrap:anywhere] whitespace-pre-wrap">{entry.body}</span>
					</div>
				);
			})}
		</div>
	);
}

function Fact({ term, children }: { term: string; children: React.ReactNode }) {
	return (
		<>
			<dt className="text-fg3">{term}</dt>
			<dd className="m-0 [overflow-wrap:anywhere] text-foreground">{children}</dd>
		</>
	);
}

/** The run that failed last, or the run going now, with its facts and newest log lines. */
export function CronIncident({
	run,
	kind,
	showRegion,
	next,
	nowMs,
	workspaceId,
	environmentId,
	resourceId,
	canWrite,
	canceling,
	logsHref,
	onOpenRun,
	onCancel,
}: {
	run: CronRun;
	kind: "failed" | "running";
	/** Names the run's region among its facts, for a job in several regions. */
	showRegion: boolean;
	/** When the job runs next; empty when it does not. */
	next: string;
	nowMs: number;
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	canWrite: boolean;
	canceling: boolean;
	logsHref: string | undefined;
	onOpenRun: (runId: string) => void;
	onCancel: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	const failed = kind === "failed";
	const startedMs = maybeTsMs(run.startedAt);
	const elapsed = runDurationMs(run, nowMs);
	const title = failed ? "Last run failed" : "Running";
	return (
		<section
			data-slot={failed ? "cron-failed" : "cron-running"}
			aria-label={title}
			className={
				failed
					? "flex min-w-0 flex-col gap-4 rounded-[10px] bg-[color-mix(in_oklch,var(--err)_5%,var(--bg))] px-5 pt-[18px] pb-5 shadow-[inset_0_0_0_1px_color-mix(in_oklch,var(--err)_28%,transparent)]"
					: "flex min-w-0 flex-col gap-4 rounded-[10px] bg-[color-mix(in_oklch,var(--info)_5%,var(--bg))] px-5 pt-[18px] pb-5 shadow-[inset_0_0_0_1px_color-mix(in_oklch,var(--info)_26%,transparent)]"
			}
		>
			<div className="flex flex-wrap items-center justify-between gap-3">
				<h2 className="m-0 flex items-center gap-2 text-[18px] font-normal tracking-[-0.02em]">
					<StatusGlyph glyph={failed ? "err" : "spin"} />
					<span className={failed ? "text-bad-fg" : undefined}>{title}</span>
					{!failed && elapsed !== undefined && (
						<span className="ml-1.5 font-mono text-[13px] font-normal text-fg3">{durationLabel(elapsed)}</span>
					)}
				</h2>
				<div className="flex gap-2">
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							onOpenRun(run.id);
						}}
					>
						Run details
					</Button>
					{failed && logsHref !== undefined && (
						<Button variant="outline" size="sm" nativeButton={false} render={<Link to={logsHref} />}>
							Open in Logs
							<ArrowRightIcon />
						</Button>
					)}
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
				</div>
			</div>
			<div className="grid grid-cols-[minmax(0,0.9fr)_minmax(0,1.1fr)] items-start gap-5 max-[1000px]:grid-cols-1">
				<dl className="m-0 grid grid-cols-[max-content_minmax(0,1fr)] gap-x-[18px] gap-y-[9px] text-[13px]">
					<Fact term="Run">
						<span className="font-mono">{formatShortId(run.id)}</span>
					</Fact>
					{showRegion && (
						<Fact term="Region">
							<span className="font-mono">{run.region}</span>
						</Fact>
					)}
					{!failed && <Fact term="Started by">{triggerLabel(run)}</Fact>}
					<Fact term="Started">
						{startedMs === undefined ? "—" : formatDateTime(startedMs, false, false, pref)}
						{startedMs !== undefined && ` (${relativeLabel(startedMs, nowMs)})`}
					</Fact>
					{failed && (
						<Fact term="Exit code">
							<span className="font-mono">{run.exitCode ?? "—"}</span>
						</Fact>
					)}
					<Fact term="Attempts">{run.attemptCount}</Fact>
					{failed && next !== "" && <Fact term="Next run">{next}</Fact>}
				</dl>
				<RunLogs
					run={run}
					workspaceId={workspaceId}
					environmentId={environmentId}
					resourceId={resourceId}
					nowMs={nowMs}
				/>
			</div>
		</section>
	);
}
