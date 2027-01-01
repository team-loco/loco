import { Code, ConnectError } from "@connectrpc/connect";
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
import { DeployStored } from "./DeployStored";

const LOCO_DEPLOY = <InlineCode>loco deploy</InlineCode>;
/** Points at the button beside the history tabs. */
const USE_DEPLOY_LATEST = (
	<>
		Use <span className="font-medium text-foreground">Deploy latest</span> below
	</>
);

/** What can deploy the resource: its stored image, a new build of its repository, or only the CLI; unknown until read. */
type Way = "unknown" | "stored" | "latest" | "cli";

/**
 * A stored image deploys again unless the build that made it failed, was canceled or lost its image,
 * or history pruning deleted the build.
 */
function useWayToDeploy(resourceId: string, environmentId: string | undefined, stored: BuildSource | undefined) {
	const buildId = stored?.buildId ?? "";
	const build = useQuery(getBuild, { buildId }, { enabled: buildId !== "" });
	const built = build.data?.build;
	const buildUsable = built !== undefined && !isBuildDead(built) && built.imageDeletionStartedAt === undefined;
	const storedRuns = stored !== undefined && (buildId === "" || buildUsable);
	const pruned = build.error !== null && ConnectError.from(build.error).code === Code.NotFound;
	const storedUnknown = buildId !== "" && built === undefined && !pruned;
	const needsSource = environmentId !== undefined && !storedRuns && !storedUnknown;
	const source = useQuery(getSource, { resourceId, environmentId: environmentId ?? "" }, { enabled: needsSource });
	const failed = build.error !== null && !pruned ? build : source;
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
	canWrite: boolean;
	buildLogsHref: (buildId: string, build?: Build) => string | undefined;
}) {
	const [newest] = deployments;
	const { way, error, retry } = useWayToDeploy(resourceId, environmentId, stored);
	const buildFailed = newest !== undefined && deploymentProblem(newest)?.reason === "build_failed";
	const failedBuild = buildFailed ? deploymentBuildId(newest) : undefined;
	// The build's times bound the link to its logs.
	const failed = useQuery(getBuild, { buildId: failedBuild ?? "" }, { enabled: failedBuild !== undefined });
	const scope = environmentId === undefined ? undefined : { workspaceId, resourceId, environmentId };
	const deploy =
		scope !== undefined && way === "stored" ? <DeployStored {...scope} name={name} canWrite={canWrite} /> : null;
	const checkError = error !== null && (
		<PartialError title="Couldn’t check how to deploy" error={error} onRetry={retry} />
	);

	if (newest === undefined || failedBuild === undefined) {
		let hint = null;
		if (!canWrite) hint = "Deploying it needs write access.";
		else if (way === "cli") hint = <>Run {LOCO_DEPLOY} to deploy it.</>;
		else if (way === "latest")
			hint = (
				<>
					{USE_DEPLOY_LATEST}, or run {LOCO_DEPLOY}.
				</>
			);
		else if (way === "stored") hint = <>Deploy it here, or run {LOCO_DEPLOY}.</>;
		return (
			<EmptyState title={newest === undefined ? "Not deployed yet" : "Not running"} action={deploy}>
				{hint}
				{checkError}
			</EmptyState>
		);
	}

	const href = buildLogsHref(failedBuild, failed.data?.build);
	const detail = deploymentProblem(newest)?.detail ?? "";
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
			{detail !== "" && <InlineCode className="whitespace-pre-wrap">{detail}</InlineCode>}
			{canWrite && way === "latest" && (
				<span className="block">
					{USE_DEPLOY_LATEST}, or run {LOCO_DEPLOY}.
				</span>
			)}
			{canWrite && way === "cli" && <span className="block">Run {LOCO_DEPLOY} to try again.</span>}
			{checkError}
		</EmptyState>
	);
}
