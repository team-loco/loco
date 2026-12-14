import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	ListWorkspaceResourcesResponseSchema,
	ResourceOrder,
	ResourceService,
} from "@gen/loco/resource/v1/resource_pb";
import { useDebounced } from "@/hooks/useDebounced";
import { collectPages } from "@/lib/collect-pages";
import { SHARED_STALE_MS } from "@/lib/query-policy";

const RESOURCE_PAGE_SIZE = 200;

/** workspaceResourcesOptions for the active transport. */
export function useWorkspaceResourcesOptions(workspaceId: string) {
	return workspaceResourcesOptions(useTransport(), workspaceId);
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

function allPagesKey(transport: Transport, workspaceId: string) {
	const input = { workspaceId, pageSize: RESOURCE_PAGE_SIZE };
	const key = createConnectQueryKey({ schema: listWorkspaceResources, input, transport, cardinality: "finite" });
	return [...key, "all-pages"] as const;
}

/**
 * Lists every resource of the workspace the caller can read, page by page; the server limits a
 * caller without workspace access to its granted resources.
 */
export function workspaceResourcesOptions(transport: Transport, workspaceId: string) {
	const client = createClient(ResourceService, transport);
	return queryOptions({
		queryKey: allPagesKey(transport, workspaceId),
		queryFn: async ({ signal }) => {
			const resources = await collectPages(async (pageToken) => {
				const page = await client.listWorkspaceResources(
					{ workspaceId, pageSize: RESOURCE_PAGE_SIZE, pageToken },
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

/** The workspace's resource with exactly this slug, or null when none has it. */
export function resourceBySlugOptions(transport: Transport, workspaceId: string, slug: string) {
	const client = createClient(ResourceService, transport);
	return queryOptions({
		queryKey: [...workspaceResourcesKey(transport, workspaceId), "by-slug", slug] as const,
		queryFn: async ({ signal }) => {
			try {
				const response = await client.getResource(
					{ key: { case: "slugKey", value: { workspaceId, slug } } },
					{ signal },
				);
				return response.resource ?? null;
			} catch (error) {
				if (error instanceof ConnectError && error.code === Code.NotFound) return null;
				throw error;
			}
		},
		enabled: workspaceId !== "" && slug !== "",
		staleTime: SHARED_STALE_MS,
	});
}

/**
 * The error of a list a caller with only resource grants asked for, left out when the server refuses
 * it because none of the grants is in the workspace: that caller sees no resources there.
 */
export function listFailure(error: Error | null, grantsOnly: boolean): Error | null {
	return grantsOnly && error !== null && ConnectError.from(error).code === Code.PermissionDenied ? null : error;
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
	const typed = text.trim();
	const paused = useDebounced(typed, SEARCH_DEBOUNCE_MS);
	const query = typed === "" ? "" : paused;
	const key = createConnectQueryKey({
		schema: listWorkspaceResources,
		input: { workspaceId, pageSize, query, orderBy: ResourceOrder.NAME },
		transport,
		cardinality: "finite",
	});
	const result = useQuery({
		queryKey: [...key, "search"],
		queryFn: async ({ signal }) =>
			await client.listWorkspaceResources({ workspaceId, pageSize, query, orderBy: ResourceOrder.NAME }, { signal }),
		enabled: enabled && workspaceId !== "",
		placeholderData: keepPreviousData,
		staleTime: SHARED_STALE_MS,
	});
	return {
		resources: result.data?.resources ?? [],
		hasMore: (result.data?.nextPageToken ?? "") !== "",
		isLoading: result.isLoading,
		isSearching: result.isFetching || query !== typed,
		error: result.error,
	};
}
