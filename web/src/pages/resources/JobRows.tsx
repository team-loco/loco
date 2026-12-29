import { useMemo } from "react";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import type { JobActivity } from "@gen/loco/resource/v1/resource_pb";

import { CellText, type DataColumn } from "@/components/design/DataTable";
import { PartialError } from "@/components/design/ErrorState";
import { FactChips } from "@/components/design/FactChips";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { Values } from "@/components/design/Values";
import { problemFacts } from "@/lib/facts";
import { configuredJob, describeSchedule, isManualJob } from "@/lib/job";
import { principalLabel } from "@/lib/deployment-utils";
import { environmentStatus } from "@/lib/resource-status";
import { formatDateTime, formatDuration, formatHourMinute, formatRelative, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";
import { timelineTicks } from "@/pages/dashboard/job-timeline";
import { MARK_CLASS, MARK_LABEL, runKind } from "@/pages/job/chart";
import { runDurationMs } from "@/pages/job/runs";
import { jobSnapshot } from "@/pages/job/state";
import { useJobActivity } from "@/pages/job/useJobActivity";

import { NameCell, plainCells, Regions, StatusCell, type SharedCellValues } from "./cells";
import { withResourceColumns } from "./columns";
import { GroupTable } from "./GroupTable";
import type { ResourceGroup } from "./query";
import { isDraftRow, regionNames, rowName, type DraftRow, type ListRow, type ResourceRow } from "./table";
import { NO_BUCKET_USAGE } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";
import { retrying, useHeldError } from "@/hooks/useHeldError";

const DAY_MS = 86_400_000;
const PAST_BUCKETS = 200;
const DASH = <span className="text-fg4">—</span>;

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
				<span className="absolute top-1/2 left-[calc(50%+4px)] max-w-[calc(50%-4px)] -translate-y-1/2 bg-panel pl-0.5 text-[11.5px] leading-[1.2] whitespace-normal text-fg3">
					No runs while paused
				</span>
			)}
		</span>
	);
}

/** How the last run ended, with a failed run's exit code beside it. */
function LastResult({ run }: { run: JobRun | undefined }) {
	const kind = run === undefined ? undefined : runKind(run);
	const failed = kind === "fail";
	return (
		<span className="flex min-w-0 items-center gap-2">
			<CellText
				text={kind === undefined ? "No runs yet" : MARK_LABEL[kind]}
				className={cn("text-[13.5px]", failed && "text-bad-fg")}
			/>
			{failed && <FactChips facts={problemFacts({ exitCode: run?.exitCode })} className="shrink-0" />}
		</span>
	);
}

/** The next run column: the time and how far off, or Paused and who paused it. */
function nextCell(
	activity: JobActivity | undefined,
	paused: boolean,
	nowMs: number,
	pref: ReturnType<typeof useTimePreferences>,
): { text: string; by?: string; facts: string[] } {
	if (paused) {
		const pausedAt = maybeTsMs(activity?.pause?.pausedAt);
		const pausedBy = activity?.pause?.pausedBy;
		return {
			text: "Paused",
			...(pausedBy === undefined ? {} : { by: `by ${principalLabel(pausedBy)}` }),
			facts: pausedAt === undefined ? [] : [formatRelative(pausedAt, nowMs, { past: true })],
		};
	}
	const next = maybeTsMs(activity?.nextRuns[0]);
	if (next === undefined) return { text: "—", facts: [] };
	return { text: formatDateTime(next, false, false, pref), facts: [formatRelative(next, nowMs)] };
}

function columns(
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity>,
	nowMs: number,
	pref: ReturnType<typeof useTimePreferences>,
): DataColumn<ListRow>[] {
	const pausedOf = ({ resource }: ResourceRow) => {
		const job = configuredJob(resource, environmentId);
		return job?.paused === true && !isManualJob(job.schedule);
	};
	const lastOf = ({ resource }: ResourceRow) =>
		activities.get(resource.id)?.lastFinishedRun ?? jobSnapshot(environmentStatus(resource, environmentId)).last;
	return [
		{
			id: "status",
			header: "Status",
			size: 120,
			accessorFn: (row) => (isDraftRow(row) ? undefined : row.cells.get(environmentId)?.status),
			meta: { fit: true, label: "Status" },
			cell: ({ row }) => (
				<StatusCell
					row={row.original}
					lastRun={isDraftRow(row.original) ? undefined : activities.get(row.original.resource.id)?.lastFinishedRun}
				/>
			),
		},
		{
			id: "name",
			header: "Job",
			size: 225,
			accessorFn: rowName,
			meta: { primary: true },
			cell: ({ row }) => {
				if (isDraftRow(row.original)) return <NameCell row={row.original} />;
				const config = configuredJob(row.original.resource, environmentId);
				const schedule = config?.schedule ?? "";
				const tz = (config?.timeZone ?? "") || "UTC";
				const sub = isManualJob(schedule) ? { facts: [] } : { long: describeSchedule(schedule), facts: [tz] };
				return <NameCell row={row.original} sub={<Values {...sub} className="text-[12.5px] text-fg3" />} />;
			},
		},
		{
			id: "regions",
			header: "Region",
			size: 110,
			accessorFn: (row) => regionNames(row)[0] ?? "",
			meta: { fit: true },
			cell: ({ row }) => <Regions row={row.original} />,
		},
		{
			id: "timeline",
			header: () => (
				<span className="absolute inset-x-2.5 top-1/2 grid -translate-y-1/2 grid-cols-3 text-[12px]">
					<span>24h ago</span>
					<span className="text-center">now</span>
					<span className="text-right">in 24h</span>
				</span>
			),
			size: 170,
			enableSorting: false,
			meta: { grow: true, label: "Timeline" },
			cell: ({ row }) =>
				isDraftRow(row.original) ? null : (
					<Timeline activity={activities.get(row.original.resource.id)} paused={pausedOf(row.original)} nowMs={nowMs} />
				),
		},
		{
			id: "last",
			header: "Last run",
			size: 170,
			enableSorting: false,
			meta: { fit: true, fitMax: 170 },
			cell: ({ row }) => {
				if (isDraftRow(row.original)) return DASH;
				const last = lastOf(row.original);
				const finished = last === undefined ? undefined : maybeTsMs(last.finishedAt);
				const took = last === undefined ? undefined : runDurationMs(last, nowMs);
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<LastResult run={last} />
						<Values
							facts={[
								...(finished === undefined ? [] : [formatRelative(finished, nowMs, { past: true })]),
								...(finished === undefined || took === undefined
									? []
									: [`took ${formatDuration(took, { seconds: true })}`]),
							]}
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
			enableSorting: false,
			meta: { fit: true, fitMax: 150 },
			cell: ({ row }) => {
				if (isDraftRow(row.original)) return DASH;
				const { text, by, facts } = nextCell(
					activities.get(row.original.resource.id),
					pausedOf(row.original),
					nowMs,
					pref,
				);
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText text={text} className="font-mono text-[12.5px]" />
						<Values {...(by === undefined ? {} : { long: by })} facts={facts} className="text-[12px] text-fg3" />
					</div>
				);
			},
		},
	];
}

/** The jobs matching the view and its job drafts, each job with its last 24 hours of runs and next 24 hours of schedule on one line; nothing while there are none. */
export function JobsGroup({
	view,
	cells,
	group,
	drafts,
}: {
	view: ResourceView;
	cells: SharedCellValues;
	group: ResourceGroup;
	drafts: DraftRow[];
}) {
	const { nowMs } = cells;
	const environmentId = cells.active?.id ?? "";
	const pref = useTimePreferences();
	const { query: activity } = useJobActivity({
		environmentId,
		resourceIds: group.resources.map((resource) => resource.id),
		windowMs: DAY_MS,
		bucketCount: PAST_BUCKETS,
		nowMs,
	});
	const activityError = useHeldError(activity.error, retrying(activity));
	const activityJobs = activity.data?.jobs;
	const activities = useMemo(() => new Map((activityJobs ?? []).map((c) => [c.resourceId, c])), [activityJobs]);
	const cols = useMemo(
		() => withResourceColumns(columns(environmentId, activities, nowMs, pref)),
		[environmentId, activities, nowMs, pref],
	);
	return (
		<GroupTable
			view={view}
			group={group}
			drafts={drafts}
			columns={cols}
			cells={plainCells(cells, NO_BUCKET_USAGE)}
			notice={
				activityError !== null && (
					<PartialError
						title="Couldn’t load job activity"
						error={activityError}
						onRetry={async () => await activity.refetch()}
					/>
				)
			}
		/>
	);
}
