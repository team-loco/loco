import { Code, ConnectError } from "@connectrpc/connect";
import { EntityType, type EntityScope } from "@gen/loco/token/v1/token_pb";

import { hasOrganizationMembership } from "@/hooks/useMyScopes";
import { elevationRequired } from "@/lib/elevation";

export class PageNotFound extends Error {}

export function notFound(): never {
	throw new PageNotFound("Page not found");
}

export function logCaughtError(error: unknown, info: { componentStack?: string | undefined }): void {
	if (error instanceof PageNotFound) return;
	console.error(error, info.componentStack);
}

/** Whether `error` says the address is absent. A refusal that asks for an elevation is not: the entity exists. */
export function resourceMissing(error: unknown, canReadWorkspace: boolean): boolean {
	if (!(error instanceof ConnectError) || elevationRequired(error)) return false;
	if (error.code === Code.NotFound || error.code === Code.InvalidArgument) return true;
	return error.code === Code.PermissionDenied && canReadWorkspace;
}

/** Refetches on focus unless the address is absent or the caller must elevate, which refetches every query itself. */
export const refetchUnlessMissing =
	(canReadWorkspace: boolean) =>
	(query: { state: { error: unknown } }): boolean =>
		!resourceMissing(query.state.error, canReadWorkspace) && !elevationRequired(query.state.error);

export interface Route {
	orgId: string;
	workspaceId: string | undefined;
	workspaceOrgId: string | undefined;
}

export function routeKnown({ orgId, workspaceId, workspaceOrgId }: Route, scopes: readonly EntityScope[]): boolean {
	const member = hasOrganizationMembership(scopes, orgId);
	if (workspaceId === undefined) return member;
	if (workspaceOrgId !== undefined && workspaceOrgId !== orgId) return false;
	return (
		member ||
		scopes.some(
			(s) =>
				s.entityType === EntityType.RESOURCE || (s.entityType === EntityType.WORKSPACE && s.entityId === workspaceId),
		)
	);
}
