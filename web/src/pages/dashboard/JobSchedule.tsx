import { useQuery } from "@connectrpc/connect-query";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { type JobActivity, type Resource, ResourceOrder, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import type { DashboardWidget, JobsWidget } from "@gen/loco/user/v1/preferences_pb";
import { keepPreviousData } from "@tanstack/react-query";
import { ArrowRightIcon } from "lucide-react";
import { Link, useNavigate } from "react-router";

import { useHeldReads } from "@/hooks/useHeldError";
import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { configuredJob, isManualJob } from "@/lib/job";
import { resourcePath, resourcesPath } from "@/lib/routes";
import { DAY_MS, formatRelative, maybeTsMs } from "@/lib/time";
import { ReasonTooltip } from "@/components/design/ReasonTooltip";
import { OutcomeBadge } from "@/pages/job/OutcomeBadge";
import { useJobActivity } from "@/pages/job/useJobActivity";

import { useSelection } from "./useSelections";
import type { DashboardScope } from "./widgets";
import { GoneResources, WidgetNotes } from "./WidgetNotes";

const ROWS = 10;
/** The API's largest page; jobs beyond it are not looked at. */
const JOBS_LOAD = 100;
const POLL_MS = 30_000;

const PENDING = <Skeleton className="h-3 w-16" />;

function LastRun({ run, href }: { run: JobRun | undefined; href: string }) {
	if (run === undefined) return <span className="text-fg3">No runs yet</span>;
	return (
		<ReasonTooltip
			reason={run.message}
			trigger={
				<Link to={`${href}&run=${run.id}`}>
					<span className="sr-only">Open the last run: </span>
					<OutcomeBadge outcome={run.outcome} attempts={run.attemptCount} />
				</Link>
			}
		/>
	);
}

function nextText(resource: Resource, environmentId: string, activity: JobActivity | undefined, nowMs: number): string {
	if (configuredJob(resource, environmentId)?.paused === true) return "Paused";
	const next = maybeTsMs(activity?.nextRuns[0]);
	return next === undefined ? "—" : formatRelative(next, nowMs);
}

function columns(
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity> | undefined,
	hrefOf: (resource: Resource) => string,
	nowMs: number,
): DataColumn<Resource>[] {
	return [
		{
			id: "name",
			header: "Job",
			minSize: 90,
			meta: { primary: true, grow: true, fit: true },
			cell: ({ row: { original: job } }) => (
				<CellText text={job.name} className="text-[14px] font-medium text-foreground" />
			),
		},
		{
			id: "last",
			header: "Last run",
			enableHiding: false,
			minSize: 80,
			meta: { fit: true },
			cell: ({ row: { original: job } }) =>
				activities === undefined ? (
					PENDING
				) : (
					<LastRun run={activities.get(job.id)?.lastFinishedRun} href={hrefOf(job)} />
				),
		},
		{
			id: "next",
			header: "Next run",
			enableHiding: false,
			minSize: 80,
			meta: { align: "end", fit: true },
			cell: ({ row: { original: job } }) =>
				activities === undefined ? (
					PENDING
				) : (
					<span className="font-mono text-[12px] whitespace-nowrap text-fg3">
						{nextText(job, environmentId, activities.get(job.id), nowMs)}
					</span>
				),
		},
	];
}

/** The environment's scheduled jobs, each with how its last run went and when it runs next. */
export function JobSchedule({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: JobsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const selection = useSelection(scope, settings.resourceIds);
	const listed = useQuery(
		listWorkspaceResources,
		{
			workspaceId,
			environmentId,
			environmentScoped: true,
			type: ResourceType.JOB,
			orderBy: ResourceOrder.NAME,
			resourceIds: selection.ids,
			pageSize: JOBS_LOAD,
		},
		{ enabled: selection.ready, placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	// Until the chosen jobs are found, the key is the one every job is read with.
	const data = selection.ready ? listed.data : undefined;
	const scheduled = (data?.resources ?? []).filter((job) => {
		const config = configuredJob(job, environmentId);
		return config !== undefined && !isManualJob(config.schedule);
	});
	const jobs = scheduled.slice(0, ROWS);
	const more = (data?.nextPageToken ?? "") !== "";
	const { query: activity } = useJobActivity({
		environmentId,
		resourceIds: jobs.map((job) => job.id),
		windowMs: DAY_MS,
		bucketCount: 1,
		nowMs,
	});
	const activities =
		activity.data === undefined ? undefined : new Map(activity.data.jobs.map((job) => [job.resourceId, job]));
	const hrefOf = (job: Resource) => resourcePath(orgId, workspaceId, job.id, { env: envSlug });
	const table = useDataTable("dashboard-job-schedule", {
		columns: columns(environmentId, activities, hrefOf, nowMs),
		data: jobs,
		getRowId: (job) => job.id,
	});
	const readError = useHeldReads([listed, activity]);
	const error = selection.error ?? readError;
	const count = data === undefined ? undefined : `${scheduled.length.toString()}${more ? "+" : ""}`;
	return (
		<Section
			title="Jobs"
			count={count}
			meta={<WidgetNotes widget={widget} scope={scope} selection={selection} />}
			actions={
				<Button
					variant="outline"
					size="sm"
					nativeButton={false}
					render={
						<Link
							to={`${resourcesPath(orgId, workspaceId)}?${new URLSearchParams({ env: envSlug, type: "job" }).toString()}`}
						/>
					}
				>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			{selection.gone ? (
				<GoneResources />
			) : error !== null ? (
				<div className="p-3">
					<PartialError
						title="Couldn’t load the jobs"
						error={error}
						// With no job listed there is no activity to read.
						onRetry={async () =>
							await selection.retry(listed.refetch, ...(jobs.length === 0 ? [] : [activity.refetch]))
						}
					/>
				</div>
			) : data !== undefined && jobs.length === 0 ? (
				<EmptyState
					title={
						settings.resourceIds.length === 0 ? (
							<>
								No scheduled jobs in <InlineCode>{envName}</InlineCode>
							</>
						) : (
							"None of the chosen jobs has a schedule"
						)
					}
				/>
			) : (
				<DataTable
					table={table}
					label="Scheduled jobs"
					loading={data === undefined}
					skeletonRows={3}
					rowAction="navigate"
					onRowClick={(row) => void navigate(hrefOf(row.original))}
				/>
			)}
		</Section>
	);
}
