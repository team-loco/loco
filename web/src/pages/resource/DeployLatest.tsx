import { useQuery } from "@connectrpc/connect-query";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Spinner } from "@/components/design/Spinner";
import { toast } from "@/lib/toast";

import type { RegionView } from "./model";
import { currentSources } from "./redeploy";
import { useDeployLatest } from "./useDeployLatest";

interface Scope {
	workspaceId: string;
	resourceId: string;
	environmentId: string;
	regions: RegionView[];
}

/** Builds the saved branch and replaces what runs now, for a service connected to a repository. */
export function DeployLatest({ canWrite, ...scope }: Scope & { canWrite: boolean }) {
	const saved = useQuery(getSource, { resourceId: scope.resourceId, environmentId: scope.environmentId });
	// Deploy latest replaces what runs now, so it needs something running.
	if (!canWrite || saved.data?.source === undefined || currentSources(scope.regions).length === 0) return null;
	// A build kept for a retry belongs to the source as it was.
	return <DeployLatestButton key={saved.data.revision.toString()} {...scope} />;
}

function DeployLatestButton({ workspaceId, resourceId, environmentId, regions }: Scope) {
	const latest = useDeployLatest(workspaceId, resourceId, environmentId, regions);
	return (
		<>
			<Button
				type="button"
				size="sm"
				className="ml-auto"
				disabled={latest.pending}
				onClick={() => {
					void latest.deployLatest().then((deployed) => {
						if (deployed) toast.success("Building and deploying the latest commit");
					});
				}}
			>
				{latest.pending && <Spinner aria-hidden />}
				{latest.retrying ? "Retry deployment" : "Deploy latest"}
			</Button>
			{latest.failure !== null && (
				<Notice tone="bad" title="Deploy latest didn't finish" className="basis-full">
					{latest.failure}
				</Notice>
			)}
		</>
	);
}
