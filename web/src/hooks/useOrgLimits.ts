import { useQuery } from "@connectrpc/connect-query";

import type { CountLimits } from "@gen/loco/config/v1/config_pb";
import { getOrgLimits } from "@gen/loco/org/v1/org-OrgService_connectquery";
import type { OrgLimits } from "@gen/loco/org/v1/org_pb";
import { getScopes } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { EntityType } from "@gen/loco/token/v1/token_pb";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { hasOrganizationMembership } from "@/hooks/useMyScopes";

/**
 * The organization's effective limits, or undefined while they load and for a caller with no scope
 * in the organization, whom GetOrgLimits refuses. A caller with only a workspace or resource scope
 * reads the workspace-level limits without who raised them and why.
 */
export function useOrgLimitDetails(orgId: string): OrgLimits | undefined {
	return useOrgLimitsRead(orgId).limits;
}

/** The limits read: `loading` is true only while a read that can succeed has no answer yet. */
export function useOrgLimitsRead(orgId: string): { limits: OrgLimits | undefined; loading: boolean } {
	const scopes = useQuery(getScopes, {});
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const held = scopes.data?.scopes ?? [];
	const inOrg = activeOrgId === orgId ? activeWorkspaceId : null;
	const inWorkspace = held.some((s) => s.entityType === EntityType.WORKSPACE && s.entityId === inOrg);
	// A resource scope names no organization; GetOrgLimits refuses one held in another.
	const onResource = held.some((s) => s.entityType === EntityType.RESOURCE);
	const scoped = hasOrganizationMembership(held, orgId) || inWorkspace || onResource;
	const query = useQuery(getOrgLimits, { orgId }, { enabled: orgId !== "" && scoped, retry: false });
	return { limits: query.data?.limits, loading: scopes.isLoading || query.isLoading };
}

export function useOrgLimits(orgId: string): CountLimits | undefined {
	return useOrgLimitDetails(orgId)?.limits;
}
