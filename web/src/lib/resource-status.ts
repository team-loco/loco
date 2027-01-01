import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import {
	type EnvironmentStatus,
	type RegionStatus,
	type Resource,
	type ResourceProblem,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";

export function environmentStatus(
	resource: Resource,
	environmentId: string | undefined,
): EnvironmentStatus | undefined {
	return resource.environmentStatuses.find((e) => e.environmentId === environmentId);
}

export type Rollout = "updating" | "failed";

/** The rollout a placement status describes: a newer deployment rolling out, or one that stopped. */
function placementRollout(status: PlacementStatus): Rollout | undefined {
	if (status === PlacementStatus.FAILED) return "failed";
	if (status === PlacementStatus.PENDING || status === PlacementStatus.DEPLOYING) return "updating";
	return undefined;
}

/** A change to regions that keep serving: a newer deployment rolling out, or one that stopped while an older one serves. */
export function rolloutState(regions: readonly RegionStatus[]): Rollout | undefined {
	const rollouts = regions.filter((r) => r.readyReplicas > 0).map((r) => placementRollout(r.placementStatus));
	return rollouts.includes("failed") ? "failed" : rollouts.find((r) => r === "updating");
}

export function environmentDomain(resource: Resource, environmentId?: string): string | null {
	const domain = resource.domains.find((d) => environmentId === undefined || d.environmentId === environmentId);
	return domain?.domain ?? null;
}

/** The rollout a problem's region is in: only a region still serving, which is healthy or degraded, has one. */
export function problemRollout(problem: ResourceProblem): Rollout | undefined {
	if (problem.status !== ResourceStatus.HEALTHY && problem.status !== ResourceStatus.DEGRADED) return undefined;
	return placementRollout(problem.placementStatus);
}

export interface FailureNotice {
	message: string;
	detail: string;
}

const FAILING = new Set([ResourceStatus.DEGRADED, ResourceStatus.UNAVAILABLE, ResourceStatus.DELETING]);

/**
 * What a failing region says while a resource is degraded, unavailable or being deleted; null when it is not failing
 * or says nothing.
 */
export function failureNotice(environment: EnvironmentStatus | undefined): FailureNotice | null {
	if (environment === undefined || !FAILING.has(environment.status)) return null;
	const region = environment.regions.find((r) => (r.message ?? "") !== "" && r.status !== ResourceStatus.HEALTHY);
	if (region?.message === undefined) return null;
	return { message: region.message, detail: region.detail };
}
