import type { Transport } from "@connectrpc/connect";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import type { QueryClient } from "@tanstack/react-query";
import { listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";

import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";

/** Refetches the workspace's resource and deployment lists and the resource's deployment history after a deploy. */
export async function invalidateDeploys(
	queryClient: QueryClient,
	transport: Transport,
	workspaceId: string,
	resourceId: string | undefined,
) {
	const deployments = (input: { workspaceId: string } | { resourceId: string }) =>
		createConnectQueryKey({ schema: listDeployments, input, transport, cardinality: undefined });
	await Promise.all([
		invalidateWorkspaceResources(queryClient, transport, workspaceId),
		...[deployments({ workspaceId }), ...(resourceId === undefined ? [] : [deployments({ resourceId })])].map(
			async (queryKey) => {
				await queryClient.invalidateQueries({ queryKey });
			},
		),
	]);
}
