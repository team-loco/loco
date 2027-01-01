import { useQuery as useConnectQuery } from "@connectrpc/connect-query";
import { listResourceAllocations } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { GlobeIcon } from "lucide-react";

import { PartialError } from "@/components/design/ErrorState";
import { FilterMenu } from "@/components/design/FilterMenu";
import { Section } from "@/components/design/Page";
import { ReservationCoverage } from "@/components/ReservationCoverage";
import { useEnvironments } from "@/hooks/useEnvironment";
import { failedRead } from "@/hooks/useHeldError";

import { BucketsGroup } from "./BucketRows";
import type { SharedCellValues } from "./cells";
import { JobsGroup } from "./JobRows";
import { VolumesGroup } from "./VolumeRows";
import { NoResourcesMatch } from "./NoResourcesMatch";
import { shownDrafts, useResourceGroup } from "./query";
import { regionNames } from "./table";
import { ResourceSearch, StatusFilter } from "./ResourceFilters";
import { ServicesGroup, WorkspaceBuilds } from "./ResourceList";
import { draftListType } from "@/lib/drafts";
import { ALL, typeOptions, type GroupKind } from "./table";
import { useResourceView } from "./useResourceView";

const GROUP_TYPES = new Set([ALL, "service", "job", "bucket", "volume"]);
const RESERVATIONS_POLL_MS = 30_000;
// The API ranks every resource when it is given no ids; this id names none, leaving the workspace build total.
const NO_RESOURCE_IDS = ["00000000-0000-0000-0000-000000000000"];

/** The workspace's services, jobs, buckets and volumes in one card, each group paging its own type under the card's search, filters and sort. */
export function ResourceGroups({ orgId, workspaceId }: { orgId: string; workspaceId: string }) {
	const view = useResourceView(orgId, workspaceId);
	const { filter, setFilter } = view;
	const environment = view.cells.active;
	const environments = useEnvironments();
	const services = useResourceGroup(view, "service");
	const jobs = useResourceGroup(view, "job");
	const buckets = useResourceGroup(view, "bucket");
	const volumes = useResourceGroup(view, "volume");
	const groups = [services, jobs, buckets, volumes];
	const drafts = shownDrafts(view.drafts, filter, regionNames);
	const reserved = [...services.resources, ...jobs.resources].map((resource) => resource.id).toSorted();
	const reservedPending = services.loading || jobs.loading;
	// A group still loading holds nothing back once the other has ids to ask about.
	const idsSettled = reserved.length > 0 || !reservedPending;
	const scope = environment?.id;
	const reservations = useConnectQuery(
		listResourceAllocations,
		{
			workspaceId,
			environmentId: environment?.id ?? "",
			resourceIds: reserved.length === 0 ? NO_RESOURCE_IDS : reserved,
			pageSize: Math.max(reserved.length, 1),
		},
		{
			enabled: environment !== undefined && idsSettled,
			meta: { scope },
			// Rows keep their reservations while the other group's ids join the request.
			placeholderData: (previous, previousQuery) => (previousQuery?.meta?.["scope"] === scope ? previous : undefined),
			refetchInterval: RESERVATIONS_POLL_MS,
		},
	);
	const cells: SharedCellValues = {
		...view.cells,
		reservations: new Map((reservations.data?.resources ?? []).map((row) => [row.resourceId, row])),
		reservationCoverage: reservations.data?.coverage,
		reservationsLoading: reservedPending || reservations.isLoading || reservations.isPlaceholderData,
		reservationsFailed: failedRead(reservations),
	};
	const groupsRead = groups.every((group) => !group.loading && group.error === null);
	const settled = groupsRead && !view.draftsPending;
	const nothingMatches = settled && drafts.length === 0 && groups.every((group) => group.resources.length === 0);
	const draftsOf = (kind: GroupKind) => drafts.filter((row) => draftListType(row.draft) === kind);
	return (
		<Section
			filters={
				<>
					<StatusFilter
						counts={view.counts}
						status={filter.status}
						onStatus={(status) => {
							setFilter({ status });
						}}
					/>
					<FilterMenu
						label="Type"
						value={filter.type}
						options={typeOptions(view.facets).filter(
							(option) => GROUP_TYPES.has(option.value) || option.value === filter.type,
						)}
						onChange={(type) => {
							setFilter({ type });
						}}
					/>
					<FilterMenu
						label="Region"
						icon={<GlobeIcon />}
						value={filter.region}
						options={view.regionOptions}
						onChange={(region) => {
							setFilter({ region });
						}}
					/>
				</>
			}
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
			{environments.error !== null && (
				<div className="px-5 py-3">
					<PartialError
						title="Couldn’t load the environments"
						error={environments.error}
						onRetry={async () => await environments.refetch()}
					/>
				</div>
			)}
			{nothingMatches ? (
				<NoResourcesMatch view={view} />
			) : (
				<>
					<ServicesGroup view={view} cells={cells} group={services} drafts={draftsOf("service")} />
					<JobsGroup view={view} cells={cells} group={jobs} drafts={draftsOf("job")} />
					<BucketsGroup view={view} cells={cells} group={buckets} drafts={draftsOf("bucket")} />
					<VolumesGroup view={view} cells={cells} group={volumes} drafts={draftsOf("volume")} />
				</>
			)}
		</Section>
	);
}
