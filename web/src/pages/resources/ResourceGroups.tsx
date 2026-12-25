import { useQuery as useConnectQuery } from "@connectrpc/connect-query";
import { listResourceAllocations } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { GlobeIcon } from "lucide-react";

import { ErrorState } from "@/components/design/ErrorState";
import { FilterMenu } from "@/components/design/FilterMenu";
import { Section } from "@/components/design/Page";
import { ReservationCoverage } from "@/components/ReservationCoverage";

import { BucketsGroup } from "./BucketRows";
import type { SharedCellValues } from "./cells";
import { JobsGroup } from "./JobRows";
import { NoResourcesMatch } from "./NoResourcesMatch";
import { shownDrafts, useResourceGroup } from "./query";
import { ResourceSearch, StatusFilter } from "./ResourceFilters";
import { ServicesGroup, WorkspaceBuilds } from "./ResourceList";
import { ALL, GROUP_PARAMS, typeOptions, type GroupKind } from "./table";
import { useResourceView } from "./useResourceView";

const GROUP_TYPES = new Set([ALL, "service", "job", "bucket"]);
const RESERVATIONS_POLL_MS = 30_000;

/** The workspace's services, jobs and buckets in one card, each group paging its own type under the card's search, filters and sort. */
export function ResourceGroups({ orgId, workspaceId }: { orgId: string; workspaceId: string }) {
	const view = useResourceView(orgId, workspaceId);
	const { state, setState, filter, setFilter } = view;
	const environment = view.cells.active;
	const input = (kind: GroupKind, type: ResourceType) => ({
		kind,
		input: view.listInput(type),
		tokens: state[GROUP_PARAMS[kind].page],
		onTokens: (tokens: string[] | null) => void setState({ [GROUP_PARAMS[kind].page]: tokens }),
		wanted: (filter.type === ALL || filter.type === kind) && !view.draftsOnly,
	});
	const services = useResourceGroup(input("service", ResourceType.SERVICE));
	const jobs = useResourceGroup(input("job", ResourceType.JOB));
	const buckets = useResourceGroup(input("bucket", ResourceType.BUCKET));
	const groups = [services, jobs, buckets];
	const drafts = shownDrafts(view.drafts, filter);
	const reserved = [...services.resources, ...jobs.resources].map((resource) => resource.id).toSorted();
	const reservations = useConnectQuery(
		listResourceAllocations,
		{
			workspaceId,
			environmentId: environment?.id ?? "",
			resourceIds: reserved,
			// The workspace build total shows even when no resource matches the filters.
			pageSize: Math.max(reserved.length, 1),
		},
		{ enabled: environment !== undefined && services.ready && jobs.ready, refetchInterval: RESERVATIONS_POLL_MS },
	);
	const cells: SharedCellValues = {
		...view.cells,
		reservations: new Map((reservations.data?.resources ?? []).map((row) => [row.resourceId, row])),
		reservationCoverage: reservations.data?.coverage,
		reservationsLoading: reservations.isLoading,
	};
	const settled = groups.every((group) => !group.loading && group.error === null);
	const nothingMatches = settled && drafts.length === 0 && groups.every((group) => group.resources.length === 0);
	const draftsOf = (kind: GroupKind) => drafts.filter((row) => row.draft.type === kind);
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
			{nothingMatches && <NoResourcesMatch view={view} />}
			{!nothingMatches && environment !== undefined && (
				<>
					<ServicesGroup view={view} cells={cells} group={services} drafts={draftsOf("service")} />
					<JobsGroup view={view} cells={{ ...cells, active: environment }} group={jobs} drafts={draftsOf("job")} />
					<BucketsGroup
						view={view}
						cells={{ ...cells, active: environment }}
						group={buckets}
						drafts={draftsOf("bucket")}
					/>
				</>
			)}
		</Section>
	);
}
