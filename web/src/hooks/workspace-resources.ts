import { keepPreviousData, queryOptions, useQuery, type QueryClient } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { getResource, listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { GetWorkspaceResponseSchema } from "@gen/loco/workspace/v1/workspace_pb";
import {
	ListWorkspaceResourcesResponseSchema,
	ResourceOrder,
	ResourceService,
	type Resource,
	type ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { collectPages } from "@/lib/collect-pages";
import { SHARED_STALE_MS } from "@/lib/query-policy";
import { useHeldRead } from "@/hooks/useHeldError";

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

/** The workspace's own record, which holds its resource count. */
function workspaceCountKey(transport: Transport, workspaceId: string) {
	return createConnectQueryKey({ schema: getWorkspace, input: { workspaceId }, transport, cardinality: undefined });
}

/** Refetches the workspace's resource lists and its resource count after a resource is created or deleted. */
export async function invalidateWorkspaceResources(
	queryClient: QueryClient,
	transport: Transport,
	workspaceId: string,
) {
	await Promise.all(
		[workspaceResourcesKey(transport, workspaceId), workspaceCountKey(transport, workspaceId)].map(async (queryKey) => {
			await queryClient.invalidateQueries({ queryKey });
		}),
	);
}

/**
 * Adds a resource created here to the workspace's cached resource count, so the count never reads
 * zero between the draft leaving the list and the refreshed count arriving, which would swap the
 * resource lists for the empty state and abort their reads.
 */
export function countCreatedResource(queryClient: QueryClient, transport: Transport, workspaceId: string) {
	queryClient.setQueryData(
		createConnectQueryKey({ schema: getWorkspace, input: { workspaceId }, transport, cardinality: "finite" }),
		(cached) =>
			cached?.workspace === undefined
				? cached
				: create(GetWorkspaceResponseSchema, {
						workspace: { ...cached.workspace, resourceCount: (cached.workspace.resourceCount ?? 0) + 1 },
					}),
	);
}

/** Refreshes every view of the workspace's resources after their settings changed in an environment. */
export async function invalidateResourceSettings(queryClient: QueryClient, transport: Transport, workspaceId: string) {
	await Promise.all([
		invalidateWorkspaceResources(queryClient, transport, workspaceId),
		queryClient.invalidateQueries({
			queryKey: createConnectQueryKey({ schema: getResource, cardinality: undefined, transport }),
		}),
	]);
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

/**
 * The workspace's resources holding each of `slugs`, checked in order until one is free, so a list of
 * candidate names costs one lookup while the first is free. A `debounceMs` waits that long before
 * asking, so a lookup for text still being typed is cancelled by the next key.
 */
export function resourcesBySlugOptions(
	transport: Transport,
	workspaceId: string,
	slugs: readonly string[],
	debounceMs = 0,
) {
	const client = createClient(ResourceService, transport);
	return queryOptions({
		queryKey: [...workspaceResourcesKey(transport, workspaceId), "by-slug", slugs] as const,
		queryFn: async ({ signal }) => {
			await pause(debounceMs, signal);
			const held: Resource[] = [];
			for (const slug of slugs) {
				try {
					const response = await client.getResource(
						{ key: { case: "slugKey", value: { workspaceId, slug } } },
						{ signal },
					);
					if (response.resource === undefined) break;
					held.push(response.resource);
				} catch (error) {
					if (error instanceof ConnectError && error.code === Code.NotFound) break;
					throw error;
				}
			}
			return held;
		},
		enabled: workspaceId !== "" && slugs.length > 0,
		staleTime: SHARED_STALE_MS,
	});
}

export async function pause(ms: number, signal: AbortSignal) {
	if (ms === 0) return;
	await new Promise((resolve) => setTimeout(resolve, ms));
	signal.throwIfAborted();
}

/**
 * The error of a list a caller with only resource grants asked for, left out when the server refuses
 * it because none of the grants is in the workspace: that caller sees no resources there.
 */
export function listFailure(error: Error | null, grantsOnly: boolean): Error | null {
	return grantsOnly && error !== null && ConnectError.from(error).code === Code.PermissionDenied ? null : error;
}

export const SEARCH_DEBOUNCE_MS = 250;

/**
 * One page of the workspace's resources whose name, slug or description holds `text`, by name;
 * the first page while `text` is empty. Typing waits for a pause before it asks the server, and the
 * previous page stays up meanwhile. `narrow` keeps one type, or what is configured in an environment.
 */
export function useResourceSearch(
	workspaceId: string,
	text: string,
	pageSize: number,
	enabled = true,
	narrow: { type?: ResourceType; environmentId?: string; environmentScoped?: boolean } = {},
) {
	const transport = useTransport();
	const client = createClient(ResourceService, transport);
	const query = text.trim();
	const request = { workspaceId, pageSize, query, orderBy: ResourceOrder.NAME, ...narrow };
	const key = createConnectQueryKey({
		schema: listWorkspaceResources,
		input: request,
		transport,
		cardinality: "finite",
	});
	const result = useQuery({
		queryKey: [...key, "search"],
		queryFn: async ({ signal }) => {
			await pause(query === "" ? 0 : SEARCH_DEBOUNCE_MS, signal);
			return await client.listWorkspaceResources(request, { signal });
		},
		enabled: enabled && workspaceId !== "",
		placeholderData: keepPreviousData,
		staleTime: SHARED_STALE_MS,
	});
	const error = useHeldRead(result);
	return {
		resources: result.data?.resources ?? [],
		hasMore: (result.data?.nextPageToken ?? "") !== "",
		isLoading: result.isLoading,
		isSearching: result.isFetching,
		error,
		refetch: result.refetch,
	};
}
