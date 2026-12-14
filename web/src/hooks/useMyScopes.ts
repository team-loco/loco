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

/** A parent chain entry: the entity a scope is held on, from the entity itself up through its parents. */
export interface EntityRef {
	entityType: EntityType;
	entityId: string;
}

/**
 * True when the caller holds exactly `scope` on one of the entities, or a system grant of it (system admin holds
 * every scope). Mirrors `covers` and `coversSystem` in api/authz/authz.go: scopes are never ranked, so write does
 * not imply read.
 */
export function holdsOn(scopes: readonly EntityScope[], entities: readonly EntityRef[], scope: Scope): boolean {
	return scopes.some((s) => {
		if (s.entityType === EntityType.SYSTEM) return s.scope === scope || s.scope === Scope.ADMIN;
		return (
			s.scope === scope &&
			entities.some((e) => e.entityId !== "" && e.entityType === s.entityType && e.entityId === s.entityId)
		);
	});
}

/** holdsOn for a resource, its workspace and its organization; an empty ID names nothing. */
export function holdsScope(
	scopes: readonly EntityScope[],
	orgId: string,
	workspaceId: string,
	scope: Scope,
	resourceId = "",
): boolean {
	return holdsOn(
		scopes,
		[
			{ entityType: EntityType.ORGANIZATION, entityId: orgId },
			{ entityType: EntityType.WORKSPACE, entityId: workspaceId },
			{ entityType: EntityType.RESOURCE, entityId: resourceId },
		],
		scope,
	);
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

	/** True when the caller reads the workspace or holds a grant on a resource, so listing its resources can succeed. */
	const canListResources = (orgId: string, workspaceId: string): boolean => {
		const grants = resourceGrants(orgId, workspaceId);
		return grants === "workspace" || (grants !== undefined && grants.length > 0);
	};

	return {
		isLoading,
		scopes,
		holds,
		resourceGrants,
		canListResources,
		orgMember: (orgId: string) => hasOrganizationMembership(scopes, orgId),
	};
}
