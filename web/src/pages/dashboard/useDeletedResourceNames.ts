import { useQuery } from "@connectrpc/connect-query";
import { listAudit } from "@gen/loco/audit/v1/audit-AuditService_connectquery";

import { useAuditAccess } from "@/hooks/useAuditAccess";

const DELETIONS = ["resource.deleted"];
const PAGE_SIZE = 500;

/** The names the audit log recorded for the workspace's deleted resources, for callers who may read it. */
export function useDeletedResourceNames(orgId: string, workspaceId: string, enabled: boolean): Map<string, string> {
	const access = useAuditAccess(orgId);
	const { data } = useQuery(
		listAudit,
		{ orgId, workspaceId, actions: DELETIONS, pageSize: PAGE_SIZE },
		{ enabled: enabled && access.org },
	);
	const names = new Map<string, string>();
	for (const record of data?.records ?? []) {
		const name = record.data?.["name"];
		if (typeof name === "string" && record.target !== undefined) names.set(record.target.id, name);
	}
	return names;
}
