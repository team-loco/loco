import { useQuery as useConnectQuery, useTransport } from "@connectrpc/connect-query";
import { queryDeploymentBuckets } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { listResourceAllocations } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type ListResourceAllocationsResponse, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { functionalUpdate } from "@tanstack/react-table";
import { SearchXIcon, XIcon } from "lucide-react";
import { useMemo, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { DataTable, useDataTable } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { ReservationCoverage } from "@/components/ReservationCoverage";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { useCurrentDeployments } from "@/hooks/useWorkspaceDeployments";
import { MARKER_NAMES } from "@/lib/deploy-markers";
import { HOUR_MS } from "@/lib/obs-time";
import { reservationLabel } from "@/lib/reservation";
import { msToTimestamp } from "@/lib/time";
import { TRAFFIC_METRICS, trafficPoints } from "@/lib/traffic";

import { ResourceCellContext, rowPath } from "./cells";
import { resourceColumns } from "./columns";
import { buildRows, isDraftRow, type DraftRow, type ListRow } from "./table";
import { useBucketUsage } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";

const ROW_BUCKETS = 6;

function rowId(row: ListRow): string {
	return isDraftRow(row) ? row.draft.id : row.resource.id;
}

/** The table of a page of resources and drafts with their reservations, traffic and deployments; the resources page and the dashboard's services group render it. */
export function ResourceList({
	view,
	resources,
	drafts,
	ready,
	loading,
	label,
	nameHeader,
	heading,
}: {
	view: ResourceView;
	resources: Resource[];
	drafts: DraftRow[];
	/** Whether the page of resources has loaded. */
	ready: boolean;
	loading: boolean;
	label: string;
	nameHeader: string;
	/** Rendered above the reservation lines and the table. */
	heading?: ReactNode;
}) {
	const navigate = useNavigate();
	const { search } = useLocation();
	const { orgId, workspaceId, environments, active, nowMs } = view.cells;
	const { state, setState } = view;
	const transport = useTransport();
	const columns = useMemo(() => resourceColumns(environments, active, nameHeader), [environments, active, nameHeader]);
	const reservations = useConnectQuery(
		listResourceAllocations,
		{
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds: resources.map((resource) => resource.id).toSorted(),
			// The workspace build total shows even when no resource matches the filters.
			pageSize: Math.max(resources.length, 1),
		},
		{ enabled: active !== undefined && ready, refetchInterval: 30_000 },
	);
	const reservationRows = new Map((reservations.data?.resources ?? []).map((row) => [row.resourceId, row]));
	const deployments = useCurrentDeployments(resources);
	const traffic = useQuery({
		...metricsQueryOptions(transport, {
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds: [],
			...TRAFFIC_METRICS[0],
			spanMs: HOUR_MS,
		}),
		enabled: active !== undefined,
	});
	const pageIds = resources.map((resource) => resource.id);
	const deployBuckets = useConnectQuery(
		queryDeploymentBuckets,
		{
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds: pageIds,
			groupByResource: true,
			startTime: msToTimestamp(nowMs - HOUR_MS),
			endTime: msToTimestamp(nowMs),
			bucketCount: ROW_BUCKETS,
			maxResourceNames: MARKER_NAMES,
		},
		{ enabled: active !== undefined && pageIds.length > 0, placeholderData: keepPreviousData },
	).data?.buckets;
	const serverRows = buildRows(resources, deployments, environments, active?.id);
	const data: ListRow[] = [...serverRows, ...drafts];
	const buckets = useBucketUsage(
		workspaceId,
		active?.id ?? "",
		serverRows.filter((row) => row.resource.type === ResourceType.BUCKET).map((row) => row.resource.id),
	);
	const sorting = [state.sort];
	const table = useDataTable("resources", {
		columns,
		data,
		getRowId: rowId,
		state: { sorting, columnVisibility: state.cols },
		manualSorting: true,
		onSortingChange: (updater) => {
			const next = functionalUpdate(updater, sorting)[0];
			if (next !== undefined) void setState({ sort: next, page: null });
		},
		onColumnVisibilityChange: (updater) => {
			void setState({ cols: functionalUpdate(updater, state.cols) });
		},
	});
	return (
		<>
			{heading}
			<ReservationCoverage coverage={reservations.data?.coverage} />
			<WorkspaceBuilds reservations={reservations.data} />
			{reservations.error !== null && (
				<div className="px-5 py-3">
					<ErrorState
						error={reservations.error}
						what="resource reservations"
						rpc={listResourceAllocations}
						onRetry={async () => await reservations.refetch()}
					/>
				</div>
			)}
			<ResourceCellContext
				value={{
					...view.cells,
					reservations: reservationRows,
					reservationCoverage: reservations.data?.coverage,
					reservationsLoading: reservations.isLoading,
					traffic: {
						points: trafficPoints([traffic.data ?? []]),
						deploys: Map.groupBy(deployBuckets ?? [], (b) => b.resourceId),
						loading: traffic.isLoading,
						failed: traffic.error !== null,
					},
					buckets,
				}}
			>
				<DataTable
					table={table}
					label={label}
					loading={loading}
					onRowClick={(row) => void navigate(rowPath(row.original, orgId, workspaceId, search))}
					rowAction="navigate"
					className="[--row-h:62px]"
					empty={
						<EmptyState
							icon={<SearchXIcon />}
							title="No resources match"
							query={view.filter.query.trim()}
							action={
								view.hasFilters && (
									<Button variant="outline" onClick={view.clearFilters}>
										<XIcon />
										Clear filters
									</Button>
								)
							}
						/>
					}
				/>
			</ResourceCellContext>
		</>
	);
}

/** Builds belong to the workspace, so their reservation shows once, beside the per-resource runtime columns. */
function WorkspaceBuilds({ reservations }: { reservations: ListResourceAllocationsResponse | undefined }) {
	if (reservations === undefined) return null;
	const cpu = reservations.workspaceBuildCpuMillicores;
	const memory = reservations.workspaceBuildMemoryBytes;
	if (cpu === 0n && memory === 0n) return null;
	return (
		<p className="m-0 px-5 py-2 font-mono text-[12px] text-fg3" data-slot="workspace-builds">
			Workspace builds {reservationLabel(cpu, false, reservations.coverage)} ·{" "}
			{reservationLabel(memory, true, reservations.coverage)}
		</p>
	);
}
