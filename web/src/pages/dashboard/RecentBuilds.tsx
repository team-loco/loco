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
	if (build.status === BuildStatus.RUNNING && startedMs !== undefined) return <Elapsed sinceMs={startedMs} />;
	const took = buildTookMs(build);
	return took === undefined ? "—" : formatDuration(took, { seconds: true });
}

function BuildCommit({ build }: { build: Build }) {
	const sha = build.gitCommit ?? "";
	const message = build.gitCommitMessage ?? "";
	if (sha === "") return <span className="text-fg3">No commit</span>;
	return (
		<span className="flex min-w-0 flex-col">
			{message !== "" && <CellText text={message} className="text-fg2" />}
			<span className="font-mono text-[11.5px] text-fg3">{shortSha(sha)}</span>
		</span>
	);
}

function columns(nowMs: number): DataColumn<Build>[] {
	return [
		{
			id: "status",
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
			minSize: 64,
			meta: { primary: true, fit: true, fitMax: 76 },
			cell: ({ row: { original: build } }) => (
				<CellText text={build.resourceName} className="text-[14px] font-medium text-foreground" />
			),
		},
		{
			id: "commit",
			header: "Commit",
			minSize: 80,
			meta: { grow: true, fit: true },
			cell: ({ row: { original: build } }) => <BuildCommit build={build} />,
		},
		{
			id: "took",
			header: "Took",
			minSize: 56,
			meta: { fit: true, cellClassName: TIME_CELL },
			cell: ({ row: { original: build } }) => <BuildTime build={build} />,
		},
		{
			id: "when",
			header: "When",
			minSize: 56,
			meta: { align: "end", fit: true, cellClassName: TIME_CELL },
			cell: ({ row: { original: build } }) => <TimeAgo ms={maybeTsMs(build.createdAt)} nowMs={nowMs} />,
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
