import { queryOptions, skipToken } from "@tanstack/react-query";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ListWorkspaceResourcesResponseSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { useMyScopes, type ResourceGrants } from "@/hooks/useMyScopes";
import { collectPages } from "@/lib/collect-pages";
import { SHARED_STALE_MS } from "@/lib/query-policy";

const RESOURCE_PAGE_SIZE = 200;

/** workspaceResourcesOptions with the signed-in user's grants on the workspace. */
export function useWorkspaceResourcesOptions(orgId: string, workspaceId: string) {
	const transport = useTransport();
	const { resourceGrants } = useMyScopes();
	return workspaceResourcesOptions(transport, workspaceId, resourceGrants(orgId, workspaceId));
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
 * Lists the workspace's resources the caller can read. A caller who cannot read the workspace
 * gets the resources its grants name, one GetResource each, since ListWorkspaceResources
 * refuses it. The query waits while grants is undefined.
 */
export function workspaceResourcesOptions(
	transport: Transport,
	workspaceId: string,
	grants: ResourceGrants | undefined,
) {
	const client = createClient(ResourceService, transport);
	const listAll = async ({ signal }: { signal: AbortSignal }) => {
		const resources = await collectPages(async (pageToken) => {
			const page = await client.listWorkspaceResources(
				{ workspaceId, pageSize: RESOURCE_PAGE_SIZE, pageToken },
				{ signal },
			);
			return { items: page.resources, nextPageToken: page.nextPageToken };
		});
		return create(ListWorkspaceResourcesResponseSchema, { resources });
	};
	const listGranted =
		(ids: readonly string[]) =>
		async ({ signal }: { signal: AbortSignal }) => {
			const fetched = await Promise.all(
				ids.map(async (id) => {
					try {
						return (await client.getResource({ key: { case: "resourceId", value: id } }, { signal })).resource;
					} catch (error) {
						// A grant can outlive its resource or its access; the other grants still list.
						if (error instanceof ConnectError && (error.code === Code.NotFound || error.code === Code.PermissionDenied))
							return undefined;
						throw error;
					}
				}),
			);
			const resources = fetched.flatMap((r) => (r?.workspaceId === workspaceId ? [r] : []));
			return create(ListWorkspaceResourcesResponseSchema, { resources });
		};
	const prefix = allPagesKey(transport, workspaceId);
	return queryOptions({
		queryKey: grants === undefined || grants === "workspace" ? prefix : [...prefix, ...grants],
		queryFn: grants === undefined ? skipToken : grants === "workspace" ? listAll : listGranted(grants),
		enabled: workspaceId !== "",
		staleTime: SHARED_STALE_MS,
	});
}
