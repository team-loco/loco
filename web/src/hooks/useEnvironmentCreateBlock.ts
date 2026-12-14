import { limitReason, limitUsage } from "@/lib/limits";
import { useOrgLimits } from "@/hooks/useOrgLimits";

/** The workspace's environment usage (null until `count` is known) and why creating another is blocked, if it is. */
export function useEnvironmentCreateBlock(
	orgId: string,
	workspaceName: string,
	canWrite: boolean,
	count: number | null,
) {
	const limits = useOrgLimits(orgId);
	const usage =
		count === null ? null : limitUsage(count, limits?.environmentsPerWorkspace, "environments", "workspace");
	const blocked = canWrite ? limitReason(usage) : `Requires Write on ${workspaceName}`;
	return { usage, blocked };
}
