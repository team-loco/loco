import { useQuery } from "@connectrpc/connect-query";
import { Link } from "react-router";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { DeploymentStatus, type BuildSource, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { deploymentProblem } from "@/lib/deployment-utils";

import { deploymentBuildId, isBuildDead } from "./builds";
import { DeployLatest } from "./DeployLatest";
import { problemLogsHref } from "./deployment-progress";
import { DeployStored } from "./DeployStored";
import type { RegionView } from "./model";

/** Where nothing runs, what the environment's newest deployment came to. */
type Newest =
	| { kind: "none" }
	| { kind: "rolling"; first: boolean; verb: "building" | "deploying" }
	| { kind: "failed"; first: boolean; deployment: Deployment };

/** What can deploy the resource: its stored image, a new build of its repository, or only the CLI; unknown until read. */
type Way = "unknown" | "stored" | "latest" | "cli";

/** Reads the newest of deployments, which are in newest-first order. */
function newestOf(deployments: readonly Deployment[]): Newest {
	const [newest] = deployments;
	const first = deployments.length === 1;
	if (newest?.status === DeploymentStatus.BUILDING) return { kind: "rolling", first, verb: "building" };
	if (newest?.status === DeploymentStatus.DEPLOYING) return { kind: "rolling", first, verb: "deploying" };
	if (newest?.status === DeploymentStatus.FAILED) return { kind: "failed", first, deployment: newest };
	return { kind: "none" };
}

/** A stored image deploys again unless the build that made it failed, was canceled or lost its image. */
function useWayToDeploy(resourceId: string, environmentId: string | undefined, stored: BuildSource | undefined) {
	const buildId = stored?.buildId ?? "";
	const build = useQuery(getBuild, { buildId }, { enabled: buildId !== "" });
	const built = build.data?.build;
	const buildUsable = built !== undefined && !isBuildDead(built) && built.imageDeletionStartedAt === undefined;
	const storedRuns = stored !== undefined && (buildId === "" || buildUsable);
	const storedUnknown = buildId !== "" && built === undefined;
	const source = useQuery(
		getSource,
		{ resourceId, environmentId: environmentId ?? "" },
		{ enabled: environmentId !== undefined && !storedRuns && !storedUnknown },
	);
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
	logsHref,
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
	logsHref: string | undefined;
	buildLogsHref: (buildId: string) => string | undefined;
}) {
	const newest = newestOf(deployments);
	const { way, error, retry } = useWayToDeploy(resourceId, environmentId, stored);
	if (newest.kind === "rolling") {
		const which = newest.first ? "The first deployment" : "A deployment";
		return <EmptyState title={`${which} is ${newest.verb}`}>Follow it under Deployments below.</EmptyState>;
	}
	const scope = environmentId === undefined ? undefined : { workspaceId, resourceId, environmentId };
	let deploy = null;
	if (scope !== undefined && way === "stored") deploy = <DeployStored {...scope} name={name} canWrite={canWrite} />;
	if (scope !== undefined && way === "latest")
		deploy = <DeployLatest {...scope} regions={regions} canWrite={canWrite} className="" />;
	const problem = error !== null && <PartialError title="Couldn’t check how to deploy" error={error} onRetry={retry} />;

	if (newest.kind === "none") {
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
			<EmptyState title="Not deployed yet" action={deploy}>
				{hint}
				{problem}
			</EmptyState>
		);
	}

	const { deployment } = newest;
	const buildId = deploymentBuildId(deployment);
	const buildFailed = deploymentProblem(deployment)?.reason === "build_failed";
	const toBuild = buildFailed && buildId !== undefined;
	const href = toBuild ? buildLogsHref(buildId) : (problemLogsHref(logsHref, deployment) ?? logsHref);
	return (
		<EmptyState
			title={newest.first ? "The first deployment failed" : "The last deployment failed"}
			action={
				<>
					{href !== undefined && (
						<Button variant="link" size="sm" nativeButton={false} render={<Link to={href} />}>
							{toBuild ? "View build logs" : "View logs"}
						</Button>
					)}
					{deploy}
				</>
			}
		>
			<span className="block">{deploymentMessage(deployment)}</span>
			{canWrite && way === "cli" && (
				<span className="block">
					Run <InlineCode>loco deploy</InlineCode> to try again.
				</span>
			)}
			{problem}
		</EmptyState>
	);
}
