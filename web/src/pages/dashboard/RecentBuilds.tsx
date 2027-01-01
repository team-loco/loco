import { useQuery } from "@connectrpc/connect-query";
import { listBuilds } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { BuildStatus, type Build } from "@gen/loco/build/v1/build_pb";
import type { BuildsWidget, DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { useNavigate } from "react-router";

import { useHeldRead } from "@/hooks/useHeldError";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { StatusBadge } from "@/components/design/StatusBadge";
import { TIME_CELL, TimeAgo } from "@/components/design/TableCells";
import { useNow } from "@/hooks/useNow";
import { shortSha } from "@/lib/github-source";
import { resourcePath } from "@/lib/routes";
import { formatDuration, maybeTsMs } from "@/lib/time";
import { buildMessage, buildStageNote, buildStatusStyle, buildTookMs, isBuildFinished } from "@/pages/resource/builds";

import { useSelection } from "./useSelections";
import { MAX_ROWS, type DashboardScope } from "./widgets";
import { GoneResources, WidgetNotes } from "./WidgetNotes";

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
						<StatusBadge {...buildStatusStyle(build.status, build.sourceType)} reason={buildMessage(build)} />
						{stage !== "" && <CellText text={stage} className="max-w-full text-[12px] text-fg3" />}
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
export function RecentBuilds({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: BuildsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const selection = useSelection(scope, settings.resourceIds);
	const listed = useQuery(
		listBuilds,
		{
			workspaceId,
			originEnvironmentId: environmentId,
			resourceIds: selection.ids,
			statuses: settings.failedOnly ? [BuildStatus.FAILED] : [],
			pageSize: MAX_ROWS,
		},
		{
			enabled: selection.ready,
			refetchInterval: (q) =>
				q.state.data?.builds.some((b) => !isBuildFinished(b.status)) === true ? POLL_MS : IDLE_POLL_MS,
		},
	);
	const listedError = useHeldRead(listed);
	// Until the chosen resources are found, the key is the one every resource is read with.
	const data = selection.ready ? listed.data : undefined;
	const table = useDataTable("dashboard-builds", {
		columns: columns(nowMs),
		data: data?.builds.slice(0, settings.rows) ?? [],
		getRowId: (build) => build.id,
	});
	// A failed refresh leaves the loaded rows in place.
	const failure = data === undefined ? (selection.error ?? listedError) : null;
	return (
		<Section title="Builds" meta={<WidgetNotes widget={widget} scope={scope} selection={selection} />}>
			{selection.gone ? (
				<GoneResources />
			) : failure !== null ? (
				<div className="p-3">
					<PartialError
						title="Couldn’t load builds"
						error={failure}
						onRetry={async () => await selection.retry(listed.refetch)}
					/>
				</div>
			) : data?.builds.length === 0 ? (
				<EmptyState
					title={
						<>
							No {settings.failedOnly ? "failed builds" : "builds"} in <InlineCode>{envName}</InlineCode>
						</>
					}
				/>
			) : (
				<DataTable
					table={table}
					label="Builds"
					loading={data === undefined}
					skeletonRows={3}
					className="[--row-h:58px]"
					rowAction="navigate"
					onRowClick={({ original: build }) =>
						void navigate(
							resourcePath(orgId, workspaceId, build.resourceId, { env: envSlug, hist: "builds", build: build.id }),
						)
					}
				/>
			)}
		</Section>
	);
}
