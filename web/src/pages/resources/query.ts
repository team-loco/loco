import type { MessageInitShape } from "@bufbuild/protobuf";
import { skipToken, useQuery as useConnectQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	ResourceOrder,
	ResourceStatus,
	type ListWorkspaceResourcesRequestSchema,
	type ResourceFacets,
} from "@gen/loco/resource/v1/resource_pb";

import { useTokenPage } from "@/hooks/useTokenPage";
import { resourcesPollMs } from "@/hooks/useWorkspaceDeployments";
import { tokenPager } from "@/lib/paging";
import { draftSearchFields, type Draft } from "@/lib/drafts";
import type { Sort } from "@/lib/sort-parser";

import { ALL, DRAFT, ENV_PREFIX, NOT_DEPLOYED, STATUS_FILTERS } from "./table";

export type ResourcesInput = MessageInitShape<typeof ListWorkspaceResourcesRequestSchema>;

/** The request fields of a status filter. */
export function statusInput(status: string): { status: ResourceStatus; notDeployed: boolean } {
	return {
		status: STATUS_FILTERS.find((f) => f.value === status)?.status ?? ResourceStatus.UNSPECIFIED,
		notDeployed: status === NOT_DEPLOYED,
	};
}

/** The count beside each status filter: all for All, the facets for the API's statuses, drafts for Draft. */
export function statusCounts(
	all: number | undefined,
	facets: ResourceFacets | undefined,
	drafts: number,
): Map<string, number> {
	const counts = new Map<string, number>([[DRAFT, drafts]]);
	if (all !== undefined) counts.set(ALL, all);
	if (facets === undefined) return counts;
	counts.set(NOT_DEPLOYED, facets.notDeployed);
	for (const c of facets.statuses) {
		const filter = STATUS_FILTERS.find((f) => f.status === c.status);
		if (filter !== undefined) counts.set(filter.value, c.count);
	}
	return counts;
}

export interface DraftFilter {
	query: string;
	status: string;
	region: string;
	type?: string;
}

/** The drafts a filter shows: drafts are services with no status, matched by name, image and regions. */
export function shownDrafts<T extends { draft: Draft }>(
	drafts: readonly T[],
	filter: DraftFilter,
	regions: (draft: T) => readonly string[] = () => [],
): T[] {
	if (filter.status !== ALL && filter.status !== DRAFT) return [];
	if (filter.type !== undefined && filter.type !== ALL && filter.type !== "service") return [];
	const q = filter.query.trim().toLowerCase();
	return drafts.filter((d) => {
		const names = regions(d);
		if (filter.region !== ALL && !names.includes(filter.region)) return false;
		return q === "" || [d.draft.name, ...draftSearchFields(d.draft), ...names].some((f) => f.toLowerCase().includes(q));
	});
}

const ORDERS: Record<string, ResourceOrder> = {
	name: ResourceOrder.NAME,
	created: ResourceOrder.CREATED,
	regions: ResourceOrder.REGION,
	replicas: ResourceOrder.REPLICAS,
	deploy: ResourceOrder.DEPLOYED,
};

/** An environment column sorts by that environment's status. */
export function resourcesOrder(sort: Sort<string>, environments: readonly Environment[], activeId: string | undefined) {
	const environment = environments.find((e) => `${ENV_PREFIX}${e.slug}` === sort.id);
	return {
		orderBy: environment === undefined ? (ORDERS[sort.id] ?? ResourceOrder.NAME) : ResourceOrder.STATUS,
		descending: sort.desc,
		sortEnvironmentId: environment?.id ?? activeId ?? "",
	};
}

const FACETS_REFRESH_MS = 60_000;

/** The total, facets and All regions count of a set of filters; allRegionsInput is undefined when the total answers the latter. */
export function useResourceFacets(countInput: ResourcesInput, allRegionsInput: ResourcesInput | undefined) {
	const counted = useConnectQuery(
		listWorkspaceResources,
		{ ...countInput, pageSize: 1, includeTotalCount: true, includeFacets: true },
		{ placeholderData: keepPreviousData, staleTime: Infinity, refetchInterval: FACETS_REFRESH_MS },
	);
	const regionsTotal = useConnectQuery(
		listWorkspaceResources,
		allRegionsInput === undefined ? skipToken : { ...allRegionsInput, pageSize: 1, includeTotalCount: true },
	).data?.totalCount;
	const total = counted.data?.totalCount;
	return { total, facets: counted.data?.facets, allRegions: allRegionsInput === undefined ? total : regionsTotal };
}

/** A polled page of resources with its pager. A Draft-only list has no next page. */
export function useResourceList(
	input: ResourcesInput,
	tokens: readonly string[],
	onTokens: (tokens: string[] | null) => void,
	draftsOnly: boolean,
) {
	const listed = useTokenPage(
		listWorkspaceResources,
		input,
		tokens,
		{ placeholderData: keepPreviousData, refetchInterval: (q) => resourcesPollMs(q.state.data?.resources) },
		null,
		() => {
			onTokens(null);
		},
	);
	const pager = tokenPager(tokens, draftsOnly ? "" : listed.nextPageToken, (page) => {
		if (!listed.query.isPlaceholderData) onTokens(page);
	});
	return { listed, pager };
}

/** One type's first page of resources with that type's own total, polled like the resources list; nothing while not wanted. */
export type ResourceGroup = ReturnType<typeof useResourceGroup>;

export function useResourceGroup(input: ResourcesInput, wanted: boolean) {
	const query = useConnectQuery(listWorkspaceResources, wanted ? { ...input, includeTotalCount: true } : skipToken, {
		placeholderData: keepPreviousData,
		refetchInterval: (q) => resourcesPollMs(q.state.data?.resources),
	});
	return { query, resources: query.data?.resources ?? [], total: query.data?.totalCount };
}
