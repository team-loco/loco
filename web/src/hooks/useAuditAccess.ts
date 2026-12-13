import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";

import { useMyScopes } from "@/hooks/useMyScopes";

/** Whether the caller reads an organization's audit log, which only its admins and installation admins do, and the installation's, which only installation admins do. */
export function useAuditAccess(orgId: string | null) {
	const scopes = useMyScopes();
	const org = orgId !== null && scopes.holds(orgId, "", Scope.ADMIN);
	const installation = scopes.scopes.some((s) => s.entityType === EntityType.SYSTEM && s.scope === Scope.ADMIN);
	return {
		isLoading: scopes.isLoading,
		org,
		installation,
		visible: org,
	};
}
