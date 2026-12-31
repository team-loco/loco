import { createConnectQueryKey } from "@connectrpc/connect-query";
import type { QueryClient } from "@tanstack/react-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { getScopes } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { getOrg } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { getWorkspace, listOrgWorkspaces } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";

// Observers mounting during the same page transition reuse recently fetched shared data.
export const SHARED_STALE_MS = 10_000;
// A workspace lookup is fresh this long for every reader of it.
export const WORKSPACE_STALE_MS = 60_000;

export function shareRecentAnswers(queryClient: QueryClient): void {
	const keys = [
		createConnectQueryKey({ schema: getConfig, cardinality: undefined }),
		createConnectQueryKey({ schema: getScopes, cardinality: undefined }),
		createConnectQueryKey({ schema: listEnvironments, cardinality: undefined }),
		createConnectQueryKey({ schema: getOrg, cardinality: undefined }),
		createConnectQueryKey({ schema: listOrgWorkspaces, cardinality: undefined }),
	];
	for (const key of keys) queryClient.setQueryDefaults(key, { staleTime: SHARED_STALE_MS });
	queryClient.setQueryDefaults(createConnectQueryKey({ schema: getWorkspace, cardinality: undefined }), {
		staleTime: WORKSPACE_STALE_MS,
	});
}

/** Mutations run even while the browser reports offline, so they fail at once instead of waiting to fire on reconnect. */
export const MUTATION_DEFAULTS = { retry: false, networkMode: "always" } as const;
