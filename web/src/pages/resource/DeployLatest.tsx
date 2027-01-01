import { useQuery } from "@connectrpc/connect-query";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { toast } from "@/lib/toast";

import { DeployButton } from "./DeployButton";
import type { RegionView } from "./model";
import { useDeployLatest } from "./useDeployLatest";

interface Scope {
	workspaceId: string;
	resourceId: string;
	environmentId: string;
	regions: RegionView[];
	className?: string;
}

/** Builds the saved branch and deploys it, for a service or job connected to a repository. */
export function DeployLatest({ canWrite, ...scope }: Scope & { canWrite: boolean }) {
	const saved = useQuery(getSource, { resourceId: scope.resourceId, environmentId: scope.environmentId });
	const source = saved.data?.source;
	if (!canWrite || source === undefined) return null;
	// A build kept for a retry belongs to the source it was built from.
	const sourceKey = [source.repository, source.branch, source.folder, source.dockerfilePath].join("\n");
	return <DeployLatestButton key={sourceKey} {...scope} />;
}

function DeployLatestButton({ workspaceId, resourceId, environmentId, regions, className = "ml-auto" }: Scope) {
	const latest = useDeployLatest(workspaceId, resourceId, environmentId, regions);
	return (
		<DeployButton
			className={className}
			label={latest.retrying ? "Retry deployment" : "Deploy latest"}
			pending={latest.pending}
			failureTitle="Deploy latest didn't finish"
			failure={latest.failure}
			onClick={() => {
				void latest.deployLatest().then((deployed) => {
					if (deployed) toast.success("Building and deploying the latest commit");
				});
			}}
		/>
	);
}
