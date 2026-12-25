import { useQuery } from "@connectrpc/connect-query";
import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { useMyScopes } from "@/hooks/useMyScopes";
import { usePollingWorkspaceResources } from "@/hooks/useWorkspaceDeployments";
import { listFailure } from "@/hooks/workspace-resources";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { buildGraph } from "./graph";

/** The environment a map shows. */
export type MapScope = Pick<DashboardScope, "orgId" | "workspaceId" | "environmentId" | "envSlug">;

/** References change only when someone edits variables. */
const REFERENCES_POLL_MS = 60_000;

/** The environment's graph. Reading references takes read on the workspace; without it there are no lines. */
export function useServiceMap(orgId: string, workspaceId: string, environmentId: string) {
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const readsReferences = grants === "workspace";
	const listed = usePollingWorkspaceResources(workspaceId);
	const outputs = useQuery(
		listResourceOutputs,
		{ environmentId },
		{ enabled: readsReferences, refetchInterval: REFERENCES_POLL_MS },
	);
	const failure = listFailure(listed.error, !readsReferences);
	// A refusal for a caller with no grant in this workspace is an empty list.
	const resources = listed.data?.resources ?? (listed.error !== null && failure === null ? [] : undefined);
	const unread = grants === undefined ? undefined : [];
	const references = readsReferences ? outputs.data?.resources : unread;
	const graph =
		resources === undefined || references === undefined ? undefined : buildGraph(resources, references, environmentId);
	return {
		graph,
		linesHidden: grants !== undefined && !readsReferences,
		error: graph === undefined ? (failure ?? outputs.error) : null,
		refetch: async () => await Promise.all([listed.refetch(), outputs.refetch()]),
	};
}
