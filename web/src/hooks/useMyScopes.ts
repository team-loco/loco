import { useQuery } from "@connectrpc/connect-query";
import { getScopes } from "@gen/loco/token/v1/token-TokenService_connectquery";
import { EntityType, Scope, type EntityScope } from "@gen/loco/token/v1/token_pb";

/** "workspace" for a caller who reads the whole workspace, else the IDs of the resources its grants name. */
export type ResourceGrants = "workspace" | readonly string[];

export const NEEDS_WRITE = "Needs write access to this resource";
export const NEEDS_ADMIN = "Needs admin access to this resource";

export function hasOrganizationMembership(scopes: readonly EntityScope[], orgId: string): boolean {
	return scopes.some(
		(scope) =>
			scope.scope !== Scope.UNSPECIFIED &&
			(scope.entityType === EntityType.SYSTEM ||
				(scope.entityType === EntityType.ORGANIZATION && scope.entityId === orgId)),
	);
}

/**
 * True when the caller holds exactly `scope` on the entity: a grant of that scope on the entity or its parents,
 * or a system grant of it (system admin holds every scope). Scopes are never ranked: write does not imply read.
 */
export function holdsScope(
	scopes: readonly EntityScope[],
	orgId: string,
	workspaceId: string,
	scope: Scope,
	resourceId = "",
): boolean {
	return scopes.some((s) => {
		if (s.entityType === EntityType.SYSTEM) return s.scope === scope || s.scope === Scope.ADMIN;
		if (s.scope !== scope) return false;
		switch (s.entityType) {
			case EntityType.ORGANIZATION:
				return orgId !== "" && s.entityId === orgId;
			case EntityType.WORKSPACE:
				return workspaceId !== "" && s.entityId === workspaceId;
			case EntityType.RESOURCE:
				return resourceId !== "" && s.entityId === resourceId;
			case EntityType.USER:
			case EntityType.UNSPECIFIED:
				return false;
		}
	});
}

export function useMyScopes({ enabled = true }: { enabled?: boolean } = {}) {
	const { data, isLoading } = useQuery(getScopes, {}, { enabled });
	const scopes = data?.scopes ?? [];

	const holds = (orgId: string, workspaceId: string, scope: Scope, resourceId = ""): boolean =>
		holdsScope(scopes, orgId, workspaceId, scope, resourceId);

	const resourceGrants = (orgId: string, workspaceId: string): ResourceGrants | undefined => {
		if (isLoading) return undefined;
		if (holds(orgId, workspaceId, Scope.READ)) return "workspace";
		const ids = scopes.filter((s) => s.entityType === EntityType.RESOURCE && s.scope === Scope.READ);
		return [...new Set(ids.map((s) => s.entityId))];
	};

	return {
		isLoading,
		scopes,
		holds,
		resourceGrants,
		orgMember: (orgId: string) => hasOrganizationMembership(scopes, orgId),
	};
}
