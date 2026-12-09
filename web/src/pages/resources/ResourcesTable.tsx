import { useQuery as useConnectQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { queryDeploymentBuckets } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { listRegions, listResourceAllocations } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	RegionAvailability,
	ResourceType,
	type ListResourceAllocationsResponse,
} from "@gen/loco/resource/v1/resource_pb";
import { reservationLabel } from "@/lib/reservation";
import { ReservationCoverage } from "@/components/ReservationCoverage";
import { useTransport } from "@connectrpc/connect-query";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { GlobeIcon, SearchXIcon, XIcon } from "lucide-react";
import type { ReactNode } from "react";
import { functionalUpdate, type ColumnSort } from "@tanstack/react-table";
import { useMemo } from "react";
import { useQueryStates } from "nuqs";
import { useLocation, useNavigate } from "react-router";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import { DataTable, useDataTable } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { FilterMenu } from "@/components/design/FilterMenu";
import { Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { useDrafts } from "@/hooks/useDrafts";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useNow } from "@/hooks/useNow";
import { workspaceMembersOptions } from "@/hooks/complete-members";
import { scopeLevel, useMyScopes } from "@/hooks/useMyScopes";
import { useCurrentDeployments } from "@/hooks/useWorkspaceDeployments";
import { useShownPage } from "@/hooks/useTokenPage";
import { MARKER_NAMES } from "@/lib/deploy-markers";
import { HOUR_MS } from "@/lib/obs-time";
import { tokenPageLabel } from "@/lib/paging";
import { msToTimestamp } from "@/lib/time";
import { TRAFFIC_METRICS, trafficPoints } from "@/lib/traffic";
import { userLabel } from "@/lib/user";

import { BucketsGroup } from "./BucketRows";
import { ResourceCellContext, rowPath } from "./cells";
import { resourceColumns } from "./columns";
import { GroupHeading } from "./GroupHeading";
import { JobsGroup } from "./JobRows";
import { resourcesOrder, shownDrafts, statusCounts, statusInput, useResourcePage, useTypeCount } from "./query";
import { useBucketUsage } from "./useBucketUsage";
import { ResourceSearch, StatusFilter } from "./ResourceFilters";
import {
	ALL,
	buildRows,
	CLEARED_FILTERS,
	draftRows,
	DRAFT,
	filtersActive,
	FILTER_URL_KEYS,
	groupOf,
	PAGE_SIZES,
	tableParsers,
	typeInput,
	typeOptions,
	isDraftRow,
	type ListRow,
} from "./table";

const NOW_TICK_MS = 60_000;
const ROW_BUCKETS = 6;

function rowId(row: ListRow): string {
	return isDraftRow(row) ? row.draft.id : row.resource.id;
}

/** The workspace's resources with their search, filters, sorting, paging and row menus; every page that lists resources renders this table. */
export function ResourcesTable({
	orgId,
	workspaceId,
	title,
	actions,
	grouped = false,
}: {
	orgId: string;
	workspaceId: string;
	/** Heads the table with this title and the number of matching resources; the resources page has its own heading. */
	title?: string;
	/** Controls in the title's row. */
	actions?: ReactNode;
	/** Lists services, jobs and buckets as groups, each with its own columns, instead of one table. */
	grouped?: boolean;
}) {
	const navigate = useNavigate();
	const { search: locationSearch } = useLocation();
	const { environments, active } = useEnvironments();
	const nowMs = useNow(NOW_TICK_MS).getTime();
	const { drafts: saved } = useDrafts(orgId, workspaceId, active?.id);
	const configQuery = useConnectQuery(getConfig, {}, { enabled: saved.length > 0 });
	const regionsQuery = useConnectQuery(
		listRegions,
		{ environmentId: active?.id ?? "" },
		{ enabled: active !== undefined },
	);
	const drafts =
		active === undefined
			? []
			: draftRows(
					saved,
					active.id,
					configQuery.data?.serviceDefaults,
					regionsQuery.data?.regions ?? [],
					configQuery.data?.defaultRegion ?? "",
				);
	const transport = useTransport();
	const { workspaceLevel } = useMyScopes();
	const members = useQuery({
		...workspaceMembersOptions(transport, workspaceId),
		enabled: workspaceLevel(orgId, workspaceId) >= scopeLevel(Scope.READ),
	});
	const creators = new Map(
		(members.data?.members ?? []).map((m) => [m.userId, userLabel({ name: m.userName, email: m.userEmail })]),
	);
	const columns = useMemo(() => resourceColumns(environments, active, grouped), [environments, active, grouped]);
	const parsers = useMemo(() => tableParsers(columns), [columns]);
	const [state, setState] = useQueryStates(parsers, {
		history: "replace",
		urlKeys: FILTER_URL_KEYS,
	});
	const filter = {
		query: state.query,
		status: state.status,
		region: state.region,
		type: state.type,
	};

	const setFilter = (patch: Partial<typeof filter>) => {
		void setState({ ...patch, page: null });
	};
	const clearFilters = () => {
		void setState({ ...CLEARED_FILTERS, page: null });
	};

	// The counts ignore the status filter, as the region counts do.
	const order = resourcesOrder(state.sort, environments, active?.id);
	const counted = {
		workspaceId,
		query: filter.query.trim(),
		region: filter.region === ALL ? "" : filter.region,
		type: typeInput(filter.type),
	};
	const draftsOnly = filter.status === DRAFT;
	const { listed, pager, allRegions } = useResourcePage(
		{ ...counted, ...order, ...statusInput(filter.status), pageSize: state.size },
		{ ...counted, includeFacets: true },
		filter.region === ALL ? undefined : { ...counted, region: "" },
		state.page,
		(page) => void setState({ page }),
		draftsOnly,
	);
	const resources = listed.query.data?.resources ?? [];
	const reservations = useConnectQuery(
		listResourceAllocations,
		{
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds: resources.map((resource) => resource.id).toSorted(),
			// The workspace build total shows even when no resource matches the filters.
			pageSize: Math.max(resources.length, 1),
		},
		{ enabled: active !== undefined && listed.query.isSuccess, refetchInterval: 30_000 },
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
	const serverRows = draftsOnly ? [] : buildRows(resources, deployments, environments, active?.id);
	const draftCount = shownDrafts(drafts, { ...filter, status: DRAFT }).length;
	const data: ListRow[] = [...serverRows, ...(state.page.length === 0 ? shownDrafts(drafts, filter) : [])];
	const groupEnv = grouped ? active : undefined;
	const serviceRows = data.filter((row) => groupOf(row) === "service");
	const jobRows = serverRows.filter((row) => groupOf(row) === "job");
	const bucketRows = serverRows.filter((row) => groupOf(row) === "bucket");
	const typeCountInput = { ...counted, ...statusInput(filter.status) };
	const jobCount = useTypeCount(typeCountInput, ResourceType.JOB, groupEnv !== undefined && jobRows.length > 0);
	const bucketCount = useTypeCount(
		typeCountInput,
		ResourceType.BUCKET,
		groupEnv !== undefined && bucketRows.length > 0,
	);
	const serviceTotal = useTypeCount(
		typeCountInput,
		ResourceType.SERVICE,
		groupEnv !== undefined && serviceRows.length > 0,
	);
	const serviceCount = serviceTotal === undefined ? undefined : serviceTotal + serviceRows.filter(isDraftRow).length;
	const buckets = useBucketUsage(
		workspaceId,
		active?.id ?? "",
		bucketRows.map((row) => row.resource.id),
	);
	const facets = listed.counts?.facets;
	const counts = statusCounts(listed.total, facets, draftCount);
	const matched = facets === undefined && !draftsOnly ? undefined : (counts.get(filter.status) ?? 0);
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, state.size, draftsOnly ? data.length : serverRows.length, matched),
		listed.query.isPlaceholderData && !draftsOnly,
	);

	const sorting = [state.sort];
	const table = useDataTable("resources", {
		columns,
		data: groupEnv === undefined ? data : serviceRows,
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

	// The environment's online regions and the regions of drafts are choices even before a resource runs there.
	const regionNames = new Set(
		(regionsQuery.data?.regions ?? [])
			.filter((r) => r.availability !== RegionAvailability.OFFLINE)
			.map((r) => r.region),
	);
	for (const draft of drafts) for (const name of draft.regions) regionNames.add(name);
	for (const r of facets?.regions ?? []) regionNames.add(r.region);
	if (filter.region !== ALL) regionNames.add(filter.region);
	const regionOptions = [
		{ value: ALL, label: "All regions", ...(allRegions === undefined ? {} : { count: allRegions }) },
		...[...regionNames].map((name) => ({
			value: name,
			label: name,
			count: facets?.regions.find((r) => r.region === name)?.count ?? 0,
		})),
	];
	const hasFilters = filtersActive(filter);
	const onSort = (sort: ColumnSort) => {
		void setState({ sort, page: null });
	};
	const showServices = groupEnv === undefined || serviceRows.length > 0 || data.length === 0;

	const filters = (
		<>
			<StatusFilter
				counts={counts}
				status={filter.status}
				onStatus={(status) => {
					setFilter({ status });
				}}
			/>
			<FilterMenu
				label="Type"
				value={filter.type}
				options={typeOptions(facets)}
				onChange={(type) => {
					setFilter({ type });
				}}
			/>
			<FilterMenu
				label="Region"
				icon={<GlobeIcon />}
				value={filter.region}
				options={regionOptions}
				onChange={(region) => {
					setFilter({ region });
				}}
			/>
		</>
	);

	return (
		<Section
			title={title}
			count={title === undefined ? undefined : matched}
			actions={actions}
			filters={filters}
			search={
				<ResourceSearch
					query={filter.query}
					onQuery={(query) => {
						setFilter({ query });
					}}
				/>
			}
		>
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
			{listed.error === null ? (
				<>
					<ResourceCellContext
						value={{
							orgId,
							workspaceId,
							environments,
							active,
							nowMs,
							creators,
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
						{groupEnv !== undefined && serviceRows.length > 0 && <GroupHeading kind="service" count={serviceCount} />}
						{showServices && (
							<DataTable
								table={table}
								label={groupEnv !== undefined && serviceRows.length > 0 ? "Services" : "Resources"}
								loading={listed.query.isPending || listed.resetting}
								onRowClick={(row) => void navigate(rowPath(row.original, orgId, workspaceId, locationSearch))}
								rowAction="navigate"
								className="[--row-h:62px]"
								empty={
									<EmptyState
										icon={<SearchXIcon />}
										title="No resources match"
										query={filter.query.trim()}
										action={
											hasFilters && (
												<Button variant="outline" onClick={clearFilters}>
													<XIcon />
													Clear filters
												</Button>
											)
										}
									/>
								}
							/>
						)}
						{groupEnv !== undefined && jobRows.length > 0 && (
							<JobsGroup rows={jobRows} count={jobCount} environment={groupEnv} sorting={sorting} onSort={onSort} />
						)}
						{groupEnv !== undefined && bucketRows.length > 0 && (
							<BucketsGroup
								rows={bucketRows}
								count={bucketCount}
								environment={groupEnv}
								sorting={sorting}
								onSort={onSort}
							/>
						)}
					</ResourceCellContext>
					<Pager
						{...pager}
						{...shown}
						total={data.length}
						pageSizes={PAGE_SIZES}
						pageSize={state.size}
						onPageSize={(size) => {
							void setState({ size: PAGE_SIZES.find((n) => n === size) ?? null, page: null });
						}}
					/>
				</>
			) : (
				<ErrorState error={listed.error} what="resources" rpc={listWorkspaceResources} onRetry={listed.query.refetch} />
			)}
		</Section>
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
