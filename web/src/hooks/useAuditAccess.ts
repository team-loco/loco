import { Scope } from "@gen/loco/token/v1/token_pb";

import { scopeLevel, useMyScopes } from "@/hooks/useMyScopes";

const ADMIN = scopeLevel(Scope.ADMIN);

/** Whether the caller reads an organization's audit log: only its admins do. */
export function useAuditAccess(orgId: string | null) {
	const scopes = useMyScopes();
	const org = orgId !== null && scopes.orgLevel(orgId) >= ADMIN;
	return {
		isLoading: scopes.isLoading,
		org,
		visible: org,
	};
}
