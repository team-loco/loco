import { useQuery } from "@connectrpc/connect-query";
import { listBuilds } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { BuildStatus, type Build } from "@gen/loco/build/v1/build_pb";
import { useNavigate } from "react-router";

import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { StatusBadge } from "@/components/design/StatusBadge";
import { TIME_CELL, TimeAgo } from "@/components/design/TableCells";
import { useNow } from "@/hooks/useNow";
import { shortSha } from "@/lib/github-source";
import { formatTotal } from "@/lib/paging";
import { resourceBuildPath } from "@/lib/routes";
import { formatDuration, maybeTsMs } from "@/lib/time";
import { buildStageNote, buildStatusStyle, buildTookMs, isBuildFinished } from "@/pages/resource/builds";

import type { DashboardScope } from "./widgets";

const ROWS = 5;
const POLL_MS = 10_000;
const IDLE_POLL_MS = 30_000;

function Elapsed({ sinceMs }: { sinceMs: number }) {
	const nowMs = useNow(1000).getTime();
	return formatDuration(nowMs - sinceMs, { seconds: true });
}

/** How long a finished build took, or how long a running one has run so far. */
function BuildTime({ build }: { build: Build }) {
	const startedMs = maybeTsMs(build.startedAt);
	if (build.status === BuildStatus.RUNNING && startedMs !== undefined) {
		return (
			<span>
				for <Elapsed sinceMs={startedMs} />
			</span>
		);
	}
	const took = buildTookMs(build);
	return took === undefined ? null : <span>took {formatDuration(took, { seconds: true })}</span>;
}

function BuildCommit({ build }: { build: Build }) {
	const sha = build.gitCommit ?? "";
	if (sha === "") return <span className="text-[12px] text-fg3">No commit</span>;
	const message = build.gitCommitMessage ?? "";
	return (
		<span className="flex min-w-0 items-baseline gap-2 text-[12px] text-fg3">
			<span className="shrink-0 font-mono text-[11.5px]">{shortSha(sha)}</span>
			{message !== "" && <CellText text={message} className="min-w-0" />}
		</span>
	);
}

function columns(nowMs: number): DataColumn<Build>[] {
	return [
		{
			id: "status",
			enableHiding: false,
			header: "Status",
			minSize: 76,
			meta: { fit: true },
			cell: ({ row: { original: build } }) => {
				const stage = buildStageNote(build);
				return (
					<span className="flex min-w-0 flex-col items-start gap-0.5">
						<StatusBadge {...buildStatusStyle(build.status, build.sourceType)} />
						{stage !== "" && <span className="text-[12px] text-fg3">{stage}</span>}
					</span>
				);
			},
		},
		{
			id: "resource",
			header: "Resource",
			minSize: 96,
			meta: { primary: true, grow: true, fit: true },
			cell: ({ row: { original: build } }) => (
				<span className="flex min-w-0 flex-col gap-0.5">
					<CellText text={build.resourceName} className="text-[14px] font-medium text-foreground" />
					<BuildCommit build={build} />
				</span>
			),
		},
		{
			id: "when",
			enableHiding: false,
			header: "When",
			minSize: 56,
			meta: { align: "end", fit: true, cellClassName: TIME_CELL },
			cell: ({ row: { original: build } }) => (
				<span className="flex flex-col items-end gap-0.5">
					<TimeAgo ms={maybeTsMs(build.createdAt)} nowMs={nowMs} />
					<BuildTime build={build} />
				</span>
			),
		},
	];
}

/** The newest source builds started for the environment. */
export function RecentBuilds({ scope }: { scope: DashboardScope }) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const listed = useQuery(
		listBuilds,
		{ workspaceId, originEnvironmentId: environmentId, pageSize: ROWS, includeTotalCount: true },
		{
			refetchInterval: (q) =>
				q.state.data?.builds.some((b) => !isBuildFinished(b.status)) === true ? POLL_MS : IDLE_POLL_MS,
		},
	);
	const total = listed.data?.totalCount;
	const table = useDataTable("dashboard-builds", {
		columns: columns(nowMs),
		data: listed.data?.builds ?? [],
		getRowId: (build) => build.id,
	});
	// A failed refresh leaves the loaded rows in place.
	const failure = listed.data === undefined ? listed.error : null;
	return (
		<Section title="Builds" count={total === undefined ? undefined : formatTotal(total)}>
			{failure !== null ? (
				<ErrorState error={failure} what="builds" rpc={listBuilds} onRetry={listed.refetch} />
			) : total === 0 ? (
				<EmptyState
					title={
						<>
							No builds in <InlineCode>{envName}</InlineCode>
						</>
					}
				/>
			) : (
				<DataTable
					table={table}
					label="Builds"
					loading={listed.isPending}
					skeletonRows={3}
					className="[--row-h:58px]"
					rowAction="navigate"
					onRowClick={({ original: build }) =>
						void navigate(resourceBuildPath(orgId, workspaceId, build.resourceId, envSlug, build.id))
					}
				/>
			)}
		</Section>
	);
}
