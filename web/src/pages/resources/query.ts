import type { MessageInitShape } from "@bufbuild/protobuf";
import { skipToken, useQuery as useConnectQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { useState } from "react";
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

import { ALL, DRAFT, NOT_DEPLOYED, STATUS_FILTERS } from "./table";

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

/** The drafts a filter shows: a draft is a resource with no status, matched by name, image and regions. */
export function shownDrafts<T extends { draft: Draft }>(
	drafts: readonly T[],
	filter: DraftFilter,
	regions: (draft: T) => readonly string[] = () => [],
): T[] {
	if (filter.status !== ALL && filter.status !== DRAFT) return [];
	const q = filter.query.trim().toLowerCase();
	return drafts.filter((d) => {
		if (filter.type !== undefined && filter.type !== ALL && filter.type !== d.draft.type) return false;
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
	status: ResourceOrder.STATUS,
};

/** Status sorts by the selected environment's status. */
export function resourcesOrder(sort: Sort<string>, activeId: string | undefined) {
	return {
		orderBy: ORDERS[sort.id] ?? ResourceOrder.NAME,
		descending: sort.desc,
		sortEnvironmentId: activeId ?? "",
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

export type ResourceGroup = ReturnType<typeof useResourceGroup>;

/**
 * One type's page of resources with that type's own total and its own pager, polled like the resources list; nothing while not wanted.
 * The page and page size belong to the group, which goes back to the first page when `input` changes.
 */
export function useResourceGroup(input: ResourcesInput, wanted: boolean, defaultSize: number) {
	const resetKey = JSON.stringify(input);
	const [paging, setPaging] = useState({ key: resetKey, tokens: [] as string[], size: defaultSize });
	// A changed key drops the stored page, so coming back to an earlier filter opens its first page.
	if (paging.key !== resetKey) setPaging({ key: resetKey, tokens: [], size: paging.size });
	const { tokens, size } = paging.key === resetKey ? paging : { tokens: [] as string[], size: paging.size };
	const query = useConnectQuery(
		listWorkspaceResources,
		wanted ? { ...input, pageSize: size, pageToken: tokens.at(-1) ?? "", includeTotalCount: true } : skipToken,
		{
			placeholderData: keepPreviousData,
			refetchInterval: (q) => resourcesPollMs(q.state.data?.resources),
		},
	);
	// A skipped query still holds the placeholder of the input before it.
	const data = wanted ? query.data : undefined;
	const settled = query.isSuccess && !query.isPlaceholderData;
	const emptyLaterPage = settled && tokens.length > 0 && query.data.resources.length === 0;
	// Deleting a later page's last row leaves its token past the end, so the group steps back to the page before.
	if (emptyLaterPage) setPaging({ key: resetKey, tokens: tokens.slice(0, -1), size });
	const pager = tokenPager(tokens, data?.nextPageToken ?? "", (next) => {
		if (!query.isPlaceholderData) setPaging({ key: resetKey, tokens: next ?? [], size });
	});
	return {
		query,
		resources: data?.resources ?? [],
		total: data?.totalCount,
		pager,
		size,
		setSize: (next: number) => {
			setPaging({ key: resetKey, tokens: [], size: next });
		},
	};
}
