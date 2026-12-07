import { useQuery } from "@connectrpc/connect-query";
import { getOrg } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { useParams } from "react-router";

import { Notice } from "@/components/design/Notice";
import { useMyScopes } from "@/hooks/useMyScopes";

import { suspensionReason } from "./suspension";

const SUSPENSION_STALE_MS = 60_000;

export function SuspensionBanner() {
	const { orgId = "" } = useParams();
	const scopes = useMyScopes();
	const canReadOrg = orgId !== "" && !scopes.isLoading && scopes.orgMember(orgId);
	// A refused lookup stays refused on mount, so the layout's not-found check does not see it pending again.
	const { data } = useQuery(
		getOrg,
		{ orgId },
		{ enabled: canReadOrg, staleTime: SUSPENSION_STALE_MS, retryOnMount: false },
	);
	const reason = suspensionReason(data?.organization);
	if (reason === null) return null;
	return (
		<Notice
			tone="bad"
			role="status"
			title="This organization is suspended."
			className="mx-[clamp(16px,3vw,28px)] mt-4 w-auto"
		>
			Its applications are stopped and deployments are refused until it is resumed. Reason: {reason}
		</Notice>
	);
}
