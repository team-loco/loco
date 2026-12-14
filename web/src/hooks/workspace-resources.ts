import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	ListWorkspaceResourcesResponseSchema,
	ResourceOrder,
	ResourceService,
} from "@gen/loco/resource/v1/resource_pb";
import { collectPages } from "@/lib/collect-pages";
import { SHARED_STALE_MS } from "@/lib/query-policy";

const RESOURCE_PAGE_SIZE = 200;

/** workspaceResourcesOptions for the active transport. */
export function useWorkspaceResourcesOptions(workspaceId: string, query = "") {
	return workspaceResourcesOptions(useTransport(), workspaceId, query);
}

/** Prefix of every list of this workspace's resources, for invalidating them after a change. */
export function workspaceResourcesKey(transport: Transport, workspaceId: string) {
	return createConnectQueryKey({
		schema: listWorkspaceResources,
		input: { workspaceId },
		transport,
		cardinality: undefined,
	});
}

function allPagesKey(transport: Transport, workspaceId: string, query: string) {
	const input = { workspaceId, pageSize: RESOURCE_PAGE_SIZE, query };
	const key = createConnectQueryKey({
		schema: listWorkspaceResources,
		input,
		transport,
		cardinality: "finite",
	});
	return [...key, "all-pages"] as const;
}

/**
 * Lists every resource of the workspace the caller can read whose name, slug or description holds
 * `query`, page by page; the server limits a caller without workspace access to its granted resources.
 */
export function workspaceResourcesOptions(transport: Transport, workspaceId: string, query = "") {
	const client = createClient(ResourceService, transport);
	return queryOptions({
		queryKey: allPagesKey(transport, workspaceId, query),
		queryFn: async ({ signal }) => {
			const resources = await collectPages(async (pageToken) => {
				const page = await client.listWorkspaceResources(
					{ workspaceId, pageSize: RESOURCE_PAGE_SIZE, pageToken, query },
					{ signal },
				);
				return { items: page.resources, nextPageToken: page.nextPageToken };
			});
			return create(ListWorkspaceResourcesResponseSchema, { resources });
		},
		enabled: workspaceId !== "",
		staleTime: SHARED_STALE_MS,
	});
}

const SEARCH_DEBOUNCE_MS = 250;

/**
 * One page of the workspace's resources whose name, slug or description holds `text`, by name;
 * the first page while `text` is empty. Typing waits for a pause before it asks the server, and the
 * previous page stays up meanwhile.
 */
export function useResourceSearch(workspaceId: string, text: string, pageSize: number, enabled = true) {
	const transport = useTransport();
	const client = createClient(ResourceService, transport);
	const query = text.trim();
	const key = createConnectQueryKey({
		schema: listWorkspaceResources,
		input: { workspaceId, pageSize, query, orderBy: ResourceOrder.NAME },
		transport,
		cardinality: "finite",
	});
	const result = useQuery({
		queryKey: [...key, "search"],
		queryFn: async ({ signal }) => {
			if (query !== "") {
				await new Promise((resolve) => setTimeout(resolve, SEARCH_DEBOUNCE_MS));
				signal.throwIfAborted();
			}
			return await client.listWorkspaceResources(
				{ workspaceId, pageSize, query, orderBy: ResourceOrder.NAME },
				{ signal },
			);
		},
		enabled: enabled && workspaceId !== "",
		placeholderData: keepPreviousData,
		staleTime: SHARED_STALE_MS,
	});
	return {
		resources: result.data?.resources ?? [],
		hasMore: (result.data?.nextPageToken ?? "") !== "",
		isLoading: result.isLoading,
		isSearching: result.isFetching,
		error: result.error,
	};
}
