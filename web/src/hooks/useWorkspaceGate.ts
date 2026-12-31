import { useQuery } from "@connectrpc/connect-query";
import type { Scope } from "@gen/loco/token/v1/token_pb";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";

import { useHeldRead } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { type GatePhase, gatePhase } from "@/lib/page-gate";

/** The workspace a page needs and whether its caller may open it; the page renders while `phase` is "waiting". */
export function useWorkspaceGate(orgId: string, workspaceId: string, needs: Scope) {
	const scopes = useMyScopes();
	const permitted = scopes.holds(orgId, workspaceId, needs);
	const query = useQuery(getWorkspace, { workspaceId }, { enabled: permitted });
	const error = useHeldRead(query);
	const workspaceLoading = permitted && query.isPending && error === null;
	const phase: GatePhase = gatePhase({
		waiting: scopes.isLoading || workspaceLoading,
		permitted,
		loaded: query.data?.workspace !== undefined,
	});
	return { phase, scopes, query, error, workspaceName: query.data?.workspace?.name };
}
