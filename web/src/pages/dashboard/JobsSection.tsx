import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { ArrowRightIcon } from "lucide-react";
import { Link, useNavigate } from "react-router";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { listWorkspaceResources, queryJobActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { type JobActivity, type Resource, ResourceType } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { StatusBadge } from "@/components/design/StatusBadge";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { configuredJob, describeSchedule, isManualJob } from "@/lib/job";
import { principalLabel } from "@/lib/deployment-utils";
import { environmentStatus } from "@/lib/resource-status";
import { resourcePath, resourcesPath } from "@/lib/routes";
import { formatDateTime, formatDuration, formatHourMinute, formatRelative, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";
import { MARK_CLASS, MARK_LABEL, runKind } from "@/pages/job/chart";
import { runDurationMs } from "@/pages/job/runs";
import { JOB_STATE_STYLE, jobSnapshot, jobState } from "@/pages/job/state";
import { useJobActivity } from "@/pages/job/useJobActivity";

import { timelineTicks } from "./job-timeline";
import { ALL } from "@/pages/resources/table";

import { viewAllSearch } from "./resource-rows";

const JOB_LIST_POLL_MS = 15_000;
const MAX_JOBS = 50;
const DAY_MS = 86_400_000;
const PAST_BUCKETS = 200;

const TICK_CLASS = {
	...MARK_CLASS,
	future: "h-2.5 bg-panel shadow-[inset_0_0_0_1.25px_color-mix(in_oklch,var(--fg)_35%,var(--bg))]",
};

function Timeline({ activity, paused, nowMs }: { activity: JobActivity | undefined; paused: boolean; nowMs: number }) {
	const pref = useTimePreferences();
	const ticks = timelineTicks(
		activity?.buckets ?? [],
		PAST_BUCKETS,
		(activity?.nextRuns ?? []).map((t) => maybeTsMs(t) ?? 0),
		nowMs,
		(ms) => formatHourMinute(ms, pref),
	);
	return (
		<span
			role="img"
			aria-label="Runs in the last 24 hours and the schedule for the next 24"
			data-slot="job-timeline"
			className="relative z-[2] block h-[30px] w-full bg-[linear-gradient(var(--line2),var(--line2))] bg-size-[100%_1px] bg-center bg-no-repeat"
		>
			<span
				aria-hidden="true"
				data-slot="job-now"
				className="absolute inset-y-px left-1/2 -ml-[0.75px] w-[1.5px] rounded-[1px] bg-foreground opacity-55"
			/>
			{ticks.map((tick) => (
				<Tooltip key={tick.key}>
					<TooltipTrigger
						render={<span />}
						data-slot="job-tick"
						className={cn(
							"absolute top-1/2 -mt-[9px] h-[18px] rounded-[1.5px]",
							tick.width !== undefined ? "ml-px rounded-[2px]" : tick.thin ? "-ml-px w-0.5" : "-ml-[2.5px] w-[5px]",
							tick.kind === "future" && "-mt-[5px] h-2.5",
							tick.kind === "future" && tick.width !== undefined && "-mt-1.5 h-3",
							TICK_CLASS[tick.kind],
						)}
						style={{
							left: `${tick.left.toFixed(2)}%`,
							...(tick.width === undefined ? {} : { width: `calc(${tick.width.toFixed(2)}% - 2px)` }),
						}}
					/>
					<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">{tick.tip}</TooltipContent>
				</Tooltip>
			))}
			{paused && (
				<span className="absolute top-1/2 left-[calc(50%+10px)] -translate-y-1/2 bg-panel px-1.5 text-[12.5px] text-fg3">
					No runs while paused
				</span>
			)}
		</span>
	);
}

function lastText(run: JobRun | undefined): string {
	if (run === undefined) return "No runs yet";
	const kind = runKind(run);
	return kind === "fail" && run.exitCode !== undefined ? `Failed, exit ${run.exitCode.toString()}` : MARK_LABEL[kind];
}

/** The next run column: the time and how far off, or Paused and who paused it. */
function nextCell(
	activity: JobActivity | undefined,
	paused: boolean,
	nowMs: number,
	pref: ReturnType<typeof useTimePreferences>,
): { text: string; sub: string } {
	if (paused) {
		const pausedAt = maybeTsMs(activity?.pause?.pausedAt);
		const pausedBy = activity?.pause?.pausedBy;
		const sub = [
			pausedBy === undefined ? "" : `by ${principalLabel(pausedBy)}`,
			pausedAt === undefined ? "" : formatRelative(pausedAt, nowMs, { past: true }),
		];
		return { text: "Paused", sub: sub.filter((s) => s !== "").join(", ") };
	}
	const next = maybeTsMs(activity?.nextRuns[0]);
	if (next === undefined) return { text: "—", sub: "" };
	return { text: formatDateTime(next, false, false, pref), sub: formatRelative(next, nowMs) };
}

function columns(
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity>,
	nowMs: number,
	pref: ReturnType<typeof useTimePreferences>,
): DataColumn<Resource>[] {
	const pausedOf = (resource: Resource) => {
		const job = configuredJob(resource, environmentId);
		return job?.paused === true && !isManualJob(job.schedule);
	};
	const lastOf = (resource: Resource) =>
		activities.get(resource.id)?.lastFinishedRun ?? jobSnapshot(environmentStatus(resource, environmentId)).last;
	return [
		{
			id: "status",
			header: "Status",
			size: 120,
			meta: { fit: true },
			cell: ({ row }) => {
				const snap = jobSnapshot(environmentStatus(row.original, environmentId));
				return (
					<StatusBadge
						{...JOB_STATE_STYLE[
							jobState(
								pausedOf(row.original),
								snap.actives,
								lastOf(row.original),
								configuredJob(row.original, environmentId)?.schedule ?? "",
							)
						]}
					/>
				);
			},
		},
		{
			id: "name",
			header: "Job",
			size: 230,
			meta: { primary: true },
			cell: ({ row }) => {
				const config = configuredJob(row.original, environmentId);
				const schedule = config?.schedule ?? "";
				const tz = (config?.timeZone ?? "") || "UTC";
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText text={row.original.name} className="text-[14.5px] font-medium text-foreground" />
						<CellText
							text={isManualJob(schedule) ? "" : `${describeSchedule(schedule)}, ${tz}`}
							className="text-[12px] text-fg3"
						/>
					</div>
				);
			},
		},
		{
			id: "timeline",
			header: () => (
				<span className="grid w-full grid-cols-3 text-[12px]">
					<span>24h ago</span>
					<span className="text-center">now</span>
					<span className="text-right">in 24h</span>
				</span>
			),
			size: 300,
			meta: { grow: true, label: "Timeline" },
			cell: ({ row }) => (
				<Timeline activity={activities.get(row.original.id)} paused={pausedOf(row.original)} nowMs={nowMs} />
			),
		},
		{
			id: "last",
			header: "Last run",
			size: 170,
			meta: { fit: true },
			cell: ({ row }) => {
				const last = lastOf(row.original);
				const finished = last === undefined ? undefined : maybeTsMs(last.finishedAt);
				const took = last === undefined ? undefined : runDurationMs(last, nowMs);
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText
							text={lastText(last)}
							className={cn("text-[13.5px]", last !== undefined && runKind(last) === "fail" && "text-bad-fg")}
						/>
						<CellText
							text={
								finished === undefined
									? ""
									: `${formatRelative(finished, nowMs, { past: true })}${took === undefined ? "" : `, ${formatDuration(took, { seconds: true })}`}`
							}
							className="font-mono text-[12px] text-fg3"
						/>
					</div>
				);
			},
		},
		{
			id: "next",
			header: "Next run",
			size: 150,
			meta: { fit: true },
			cell: ({ row }) => {
				const { text, sub } = nextCell(activities.get(row.original.id), pausedOf(row.original), nowMs, pref);
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText text={text} className="font-mono text-[12.5px]" />
						<CellText text={sub} className="text-[12px] text-fg3" />
					</div>
				);
			},
		},
	];
}

/** The jobs of an environment, each with its last 24 hours of runs and next 24 hours of schedule on one line. */
export function JobsSection({
	orgId,
	workspaceId,
	environmentId,
	envName,
	nowMs,
}: {
	orgId: string;
	workspaceId: string;
	environmentId: string;
	envName: string;
	nowMs: number;
}) {
	const pref = useTimePreferences();
	const navigate = useNavigate();
	const listed = useQuery(
		listWorkspaceResources,
		{
			workspaceId,
			environmentId,
			environmentScoped: true,
			type: ResourceType.JOB,
			pageSize: MAX_JOBS,
			includeTotalCount: true,
		},
		{ placeholderData: keepPreviousData, refetchInterval: JOB_LIST_POLL_MS },
	);
	const jobs = listed.data?.resources ?? [];
	const { query: activity } = useJobActivity({
		environmentId,
		resourceIds: jobs.map((c) => c.id),
		windowMs: DAY_MS,
		bucketCount: PAST_BUCKETS,
		nowMs,
	});
	const activities = new Map((activity.data?.jobs ?? []).map((c) => [c.resourceId, c]));
	const table = useDataTable("dashboard-jobs", {
		columns: columns(environmentId, activities, nowMs, pref),
		data: jobs,
		getRowId: (resource) => resource.id,
	});
	if (listed.error !== null)
		return (
			<Section title="Jobs">
				<ErrorState error={listed.error} what="the jobs" rpc={listWorkspaceResources} onRetry={listed.refetch} />
			</Section>
		);
	if (jobs.length === 0) return null;
	const failure = activity.error;
	return (
		<Section
			title="Jobs"
			count={listed.data?.totalCount ?? jobs.length}
			actions={
				<Button
					variant="outline"
					size="sm"
					nativeButton={false}
					render={
						<Link
							to={`${resourcesPath(orgId, workspaceId)}${viewAllSearch(envName, { query: "", status: ALL, region: ALL, type: "job" })}`}
						/>
					}
				>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			{failure !== null && (
				<ErrorState error={failure} what="job activity" rpc={queryJobActivity} onRetry={activity.refetch} />
			)}
			<DataTable
				table={table}
				label="Jobs"
				loading={listed.isPending}
				rowAction="navigate"
				onRowClick={(row) => {
					void navigate(resourcePath(orgId, workspaceId, row.original.id, { env: envName }));
				}}
			/>
		</Section>
	);
}
