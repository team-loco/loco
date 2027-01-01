import { useQuery } from "@connectrpc/connect-query";
import { Link } from "react-router";
import type { Build } from "@gen/loco/build/v1/build_pb";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import type { BuildSource, Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { deploymentProblem } from "@/lib/deployment-utils";

import { deploymentBuildId, isBuildDead } from "./builds";
import { DeployLatest } from "./DeployLatest";
import { DeployStored } from "./DeployStored";
import type { RegionView } from "./model";

/** What can deploy the resource: its stored image, a new build of its repository, or only the CLI; unknown until read. */
type Way = "unknown" | "stored" | "latest" | "cli";

/** A stored image deploys again unless the build that made it failed, was canceled or lost its image. */
function useWayToDeploy(resourceId: string, environmentId: string | undefined, stored: BuildSource | undefined) {
	const buildId = stored?.buildId ?? "";
	const build = useQuery(getBuild, { buildId }, { enabled: buildId !== "" });
	const built = build.data?.build;
	const buildUsable = built !== undefined && !isBuildDead(built) && built.imageDeletionStartedAt === undefined;
	const storedRuns = stored !== undefined && (buildId === "" || buildUsable);
	const storedUnknown = buildId !== "" && built === undefined;
	const needsSource = environmentId !== undefined && !storedRuns && !storedUnknown;
	const source = useQuery(getSource, { resourceId, environmentId: environmentId ?? "" }, { enabled: needsSource });
	const failed = build.error !== null ? build : source;
	let way: Way = "cli";
	if (storedRuns) way = "stored";
	else if (storedUnknown || source.data === undefined) way = "unknown";
	else if (source.data.source !== undefined) way = "latest";
	return { way, error: failed.error, retry: failed.refetch };
}

/** The overview of a resource that runs nowhere in the environment. */
export function NotDeployedYet({
	name,
	workspaceId,
	resourceId,
	environmentId,
	stored,
	deployments,
	regions,
	canWrite,
	buildLogsHref,
}: {
	name: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string | undefined;
	stored: BuildSource | undefined;
	/** The environment's deployments, newest first. */
	deployments: readonly Deployment[];
	regions: RegionView[];
	canWrite: boolean;
	buildLogsHref: (buildId: string, build?: Build) => string | undefined;
}) {
	const [newest] = deployments;
	const { way, error, retry } = useWayToDeploy(resourceId, environmentId, stored);
	const buildId = newest === undefined ? undefined : deploymentBuildId(newest);
	const buildFailed = newest !== undefined && deploymentProblem(newest)?.reason === "build_failed";
	const toBuild = buildFailed && buildId !== undefined;
	// The build's times bound the link to its logs.
	const failed = useQuery(getBuild, { buildId: buildId ?? "" }, { enabled: toBuild });
	const scope = environmentId === undefined ? undefined : { workspaceId, resourceId, environmentId };
	let deploy = null;
	if (scope !== undefined && way === "stored") deploy = <DeployStored {...scope} name={name} canWrite={canWrite} />;
	if (scope !== undefined && way === "latest")
		deploy = <DeployLatest {...scope} regions={regions} canWrite={canWrite} className="" />;
	const problem = error !== null && <PartialError title="Couldn’t check how to deploy" error={error} onRetry={retry} />;

	if (newest === undefined || !toBuild) {
		let hint = null;
		if (!canWrite) hint = "Deploying it needs write access.";
		else if (way === "cli")
			hint = (
				<>
					Run <InlineCode>loco deploy</InlineCode> to deploy it.
				</>
			);
		else if (way !== "unknown")
			hint = (
				<>
					Deploy it here, or run <InlineCode>loco deploy</InlineCode>.
				</>
			);
		return (
			<EmptyState title={newest === undefined ? "Not deployed yet" : "Not running"} action={deploy}>
				{hint}
				{problem}
			</EmptyState>
		);
	}

	const href = buildLogsHref(buildId, failed.data?.build);
	return (
		<EmptyState
			title={deployments.length === 1 ? "The first deployment failed" : "The last deployment failed"}
			action={
				<>
					{href !== undefined && (
						<Button variant="link" size="sm" nativeButton={false} render={<Link to={href} />}>
							View build logs
						</Button>
					)}
					{deploy}
				</>
			}
		>
			<span className="block">{deploymentMessage(newest)}</span>
			{canWrite && way === "cli" && (
				<span className="block">
					Run <InlineCode>loco deploy</InlineCode> to try again.
				</span>
			)}
			{problem}
		</EmptyState>
	);
}
