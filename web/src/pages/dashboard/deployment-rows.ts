import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { isInFlight } from "@/lib/deployment-utils";

export const ALL_DEPLOYMENTS = "all";

export const DEPLOYMENT_FILTERS: {
	value: "running" | "progress" | "failed";
	label: string;
	statuses: DeploymentStatus[];
}[] = [
	{ value: "running", label: "Running", statuses: [DeploymentStatus.RUNNING] },
	{
		value: "progress",
		label: "In progress",
		statuses: Object.values(DeploymentStatus).filter(
			(s): s is DeploymentStatus => typeof s !== "string" && isInFlight(s),
		),
	},
	{
		value: "failed",
		label: "Failed",
		statuses: [DeploymentStatus.FAILED, DeploymentStatus.DEGRADED],
	},
];

/** The statuses a filter lists; empty for all of them. */
export function filterStatuses(filter: string): DeploymentStatus[] {
	return DEPLOYMENT_FILTERS.find((f) => f.value === filter)?.statuses ?? [];
}
