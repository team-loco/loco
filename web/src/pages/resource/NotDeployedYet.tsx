import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { EmptyState } from "@/components/design/EmptyState";
import { InlineCode } from "@/components/design/InlineCode";

import { DeployStored } from "./DeployStored";
import type { RegionView } from "./model";

const ROLLING_OUT = new Set([DeploymentStatus.BUILDING, DeploymentStatus.DEPLOYING]);

/** The overview of a resource that runs nowhere in the environment. Where it has an image stored,
 * it deploys the stored settings; otherwise it points to `loco deploy`. */
export function NotDeployedYet({
	name,
	workspaceId,
	resourceId,
	environmentId,
	storedImage,
	regions,
	canWrite,
}: {
	name: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string | undefined;
	storedImage: string | undefined;
	regions: RegionView[];
	canWrite: boolean;
}) {
	const deploysStored = storedImage !== undefined && environmentId !== undefined;
	if (!deploysStored) {
		return (
			<EmptyState title="Not deployed yet">
				Run <InlineCode>loco deploy</InlineCode> to create the first deployment of <InlineCode>{name}</InlineCode>.
			</EmptyState>
		);
	}
	// A first rollout already on its way has the settings; a second click would only queue another.
	const rolling = regions.some((region) => region.history.some((deployment) => ROLLING_OUT.has(deployment.status)));
	return (
		<EmptyState
			title="Not deployed yet"
			action={
				<DeployStored
					workspaceId={workspaceId}
					resourceId={resourceId}
					environmentId={environmentId}
					canWrite={canWrite}
					rolling={rolling}
				/>
			}
		>
			Deploy <InlineCode>{name}</InlineCode>&apos;s saved settings, or run <InlineCode>loco deploy</InlineCode>.
		</EmptyState>
	);
}
