import type { BucketSpec } from "@gen/loco/deployment/v1/bucket_pb";
import {
	DeploymentStatus,
	DeploymentTrigger,
	PlacementStatus,
	type BuildSource,
	type JobDeploymentSpec,
	type Deployment,
	type DeploymentPlacement,
	type DeploymentSpec,
	type Problem,
	type RegionDeploymentTarget,
	type ServiceDeploymentSpec,
} from "@gen/loco/deployment/v1/deployment_pb";

import { shortSha } from "@/lib/github-source";
import { imageTag } from "@/lib/image";
import { maybeTsMs } from "@/lib/time";

export function getServiceSpec(deployment: Deployment): ServiceDeploymentSpec | undefined {
	if (!deployment.spec?.spec) {
		return undefined;
	}

	if (deployment.spec.spec.case === "service") {
		return deployment.spec.spec.value;
	}

	return undefined;
}

export function getJobSpec(deployment: Deployment): JobDeploymentSpec | undefined {
	const spec = deployment.spec?.spec;
	return spec?.case === "job" ? spec.value : undefined;
}

export function getBucketSpec(deployment: Deployment): BucketSpec | undefined {
	const spec = deployment.spec?.spec;
	return spec?.case === "bucket" ? spec.value : undefined;
}

/** The sizing of a region of a service or job spec; without a region, the first region's. */
export function regionTarget(
	spec: ServiceDeploymentSpec | JobDeploymentSpec | undefined,
	region?: string,
): RegionDeploymentTarget | undefined {
	if (spec === undefined) return undefined;
	return region === undefined ? Object.values(spec.regions)[0] : spec.regions[region];
}

/** A copy of a deployment spec whose service sizing keeps only the given regions. */
export function specForRegions(spec: DeploymentSpec, regions: readonly string[]): DeploymentSpec {
	if (spec.spec.case !== "service") return spec;
	const service = spec.spec.value;
	const sized = Object.entries(service.regions).filter(([region]) => regions.includes(region));
	return { ...spec, spec: { case: "service", value: { ...service, regions: Object.fromEntries(sized) } } };
}

export function placementIn(d: Deployment | undefined, region: string): DeploymentPlacement | undefined {
	return d?.placements.find((p) => p.region === region);
}

export function deploymentRegions(d: Deployment): string[] {
	return d.placements.map((p) => p.region);
}

/** The first problem any region of the deployment reports. */
export function deploymentProblem(d: Deployment): Problem | undefined {
	return d.placements.find((p) => p.problem !== undefined)?.problem;
}

export function desiredReplicas(d: Deployment): number {
	return d.placements.reduce((sum, p) => sum + p.desiredReplicas, 0);
}

/** The deployment status that matches a placement status. */
export function placementPhase(status: PlacementStatus): DeploymentStatus {
	switch (status) {
		case PlacementStatus.PENDING:
			return DeploymentStatus.BUILDING;
		case PlacementStatus.DEPLOYING:
			return DeploymentStatus.DEPLOYING;
		case PlacementStatus.RUNNING:
			return DeploymentStatus.RUNNING;
		case PlacementStatus.DEGRADED:
			return DeploymentStatus.DEGRADED;
		case PlacementStatus.CRASHED:
			return DeploymentStatus.CRASHED;
		case PlacementStatus.FAILED:
			return DeploymentStatus.FAILED;
		case PlacementStatus.CANCELED:
			return DeploymentStatus.CANCELED;
		case PlacementStatus.SUPERSEDED:
			return DeploymentStatus.SUPERSEDED;
		case PlacementStatus.UNSPECIFIED:
			return DeploymentStatus.UNSPECIFIED;
	}
}

/** The build identity shared by full deployments and list summaries. */
export function deploymentBuild(d: Deployment): BuildSource | undefined {
	return d.build ?? getServiceSpec(d)?.build ?? getJobSpec(d)?.build;
}

export function deploymentImage(d: Deployment): string {
	return deploymentBuild(d)?.image ?? "";
}

/**
 * When a finished deployment's rollout ended: when it turned ready, else when it ended, else its last
 * status change. Undefined while it is in flight or its status is unknown.
 */
export function deploymentEndMs(d: Deployment): number | undefined {
	if (d.status === DeploymentStatus.UNSPECIFIED || isInFlight(d.status)) return undefined;
	return maybeTsMs(d.startedAt) ?? maybeTsMs(d.completedAt) ?? maybeTsMs(d.updatedAt);
}

export function isInFlight(phase: DeploymentStatus): boolean {
	switch (phase) {
		case DeploymentStatus.BUILDING:
			return true;
		case DeploymentStatus.DEPLOYING:
			return true;
		case DeploymentStatus.UNSPECIFIED:
			return false;
		case DeploymentStatus.RUNNING:
			return false;
		case DeploymentStatus.DEGRADED:
			return false;
		case DeploymentStatus.CRASHED:
			return false;
		case DeploymentStatus.SUPERSEDED:
			return false;
		case DeploymentStatus.FAILED:
			return false;
		case DeploymentStatus.CANCELED:
			return false;
	}
}

export function deploymentActor(d: Deployment): string {
	const who = d.requestedBy;
	if (who?.type === "api_token") return who.name === "" ? "Deleted token" : who.name;
	return who === undefined ? "" : principalLabel(who);
}

/** A principal's name, else its email, else its id. */
export function principalLabel(who: { name: string; email: string; id: string }): string {
	if (who.name !== "") return who.name;
	return who.email !== "" ? who.email : who.id;
}

const METHOD_LABEL: Record<string, string> = {
	cli_session: "CLI",
	session: "Dashboard",
	api_token: "API token",
};

/** The client label for a credential type: CLI, Dashboard or API token; empty for any other. */
export function credentialLabel(credentialType: string | undefined): string {
	return METHOD_LABEL[credentialType ?? ""] ?? "";
}

export function deploymentMethod(d: Deployment): string {
	return credentialLabel(d.requestedBy?.credentialType);
}

/** What the deployment runs: its commit, or its image tag. */
export function deploymentRef(d: Deployment): string {
	const sha = d.commit?.sha ?? "";
	return sha === "" ? imageTag(deploymentImage(d)) : shortSha(sha);
}

/** What started the deployment, such as "Rollback" or "Deploy". */
export function deploymentTrigger(d: Deployment): string {
	switch (d.trigger) {
		case DeploymentTrigger.ROLLBACK:
			return "Rollback";
		case DeploymentTrigger.REDEPLOY:
			return "Redeploy";
		case DeploymentTrigger.SCALE:
			return "Settings change";
		case DeploymentTrigger.PUSH:
			return "Push";
		case DeploymentTrigger.DEPLOY:
		case DeploymentTrigger.UNSPECIFIED:
			return "Deploy";
	}
}

/** What the deployment does, such as "Deploy 3e8a51d" or "Rollback to v1.2". */
export function deploymentHeadline(d: Deployment, ref = deploymentRef(d)): string {
	switch (d.trigger) {
		case DeploymentTrigger.ROLLBACK:
			return `Rollback to ${ref}`;
		case DeploymentTrigger.REDEPLOY:
			return `Redeploy of ${ref}`;
		case DeploymentTrigger.SCALE:
			return "Settings change";
		case DeploymentTrigger.PUSH:
			return `Push ${ref}`;
		case DeploymentTrigger.DEPLOY:
		case DeploymentTrigger.UNSPECIFIED:
			return `Deploy ${ref}`;
	}
}
