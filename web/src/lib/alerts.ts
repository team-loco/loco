import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceStatus, type RegionStatus, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { environmentStatus, rolloutState, type Rollout } from "@/lib/resource-status";
import { maybeTsMs } from "@/lib/time";

export interface Alert {
	key: string;
	resourceId: string;
	name: string;
	slug: string;
	description: string;
	region: string;
	status: ResourceStatus;
	rollout: Rollout | undefined;
	message: string;
	sinceMs: number | undefined;
}

function unhealthy(status: ResourceStatus): boolean {
	switch (status) {
		case ResourceStatus.DEGRADED:
			return true;
		case ResourceStatus.UNAVAILABLE:
			return true;
		case ResourceStatus.UNKNOWN:
			return true;
		case ResourceStatus.DEPLOYING:
			return false;
		case ResourceStatus.HEALTHY:
			return false;
		case ResourceStatus.PAUSED:
			return false;
		case ResourceStatus.UNSPECIFIED:
			return false;
	}
}

export function needsAttention(region: RegionStatus): boolean {
	return (
		unhealthy(region.status) ||
		region.placementStatus === PlacementStatus.FAILED ||
		region.placementStatus === PlacementStatus.CRASHED
	);
}

export function buildAlerts(resources: Resource[], environmentId: string): Alert[] {
	return resources.flatMap((resource) =>
		(environmentStatus(resource, environmentId)?.regions ?? [])
			.filter((r) => needsAttention(r) || r.status === ResourceStatus.DEPLOYING)
			.map((r) => ({
				key: `${resource.id}/${r.region}`,
				resourceId: resource.id,
				name: resource.name,
				slug: resource.slug,
				description: resource.description ?? "",
				region: r.region,
				status: r.status,
				rollout: rolloutState([r]),
				message: r.message ?? "",
				sinceMs: maybeTsMs(r.statusSince),
			})),
	);
}

export function alertedResourceCount(alerts: Alert[]): number {
	return new Set(alerts.map((a) => a.resourceId)).size;
}
