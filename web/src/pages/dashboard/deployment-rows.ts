import {
	type DeploymentBucket,
	DeploymentStatus,
	type DeploymentStatusCount,
} from "@gen/loco/deployment/v1/deployment_pb";

import { isInFlight } from "@/lib/deployment-utils";

/** How many of the newest deployments are grouped into rollouts, the API's largest page. */
export const DEPLOYMENT_LOAD = 200;
export const ROLLOUT_ROWS = 10;
export const ALL_DEPLOYMENTS = "all";
export const HALF_HOUR_MS = 30 * 60_000;
/** The half hours charted: the last 24 hours and the one in progress. */
export const ACTIVITY_BARS = 49;

/** The charted window that ends with the half hour containing `nowMs`. */
export function activityWindow(nowMs: number): { startMs: number; endMs: number } {
	const endMs = Math.floor(nowMs / HALF_HOUR_MS) * HALF_HOUR_MS + HALF_HOUR_MS;
	return { startMs: endMs - ACTIVITY_BARS * HALF_HOUR_MS, endMs };
}

/** One half hour of deployments: failed, in progress, and every other one. */
export interface ActivityBar {
	startMs: number;
	failed: number;
	progress: number;
	rest: number;
}

export function activityBars(buckets: readonly DeploymentBucket[], startMs: number): ActivityBar[] {
	const byIndex = new Map(buckets.map((bucket) => [bucket.index, bucket]));
	return Array.from({ length: ACTIVITY_BARS }, (_, index) => {
		const bucket = byIndex.get(index);
		const counts = deploymentCounts(bucket?.statusCounts ?? []);
		const failed = counts.get("failed") ?? 0;
		const progress = counts.get("progress") ?? 0;
		return {
			startMs: startMs + index * HALF_HOUR_MS,
			failed,
			progress,
			rest: (bucket?.deploymentCount ?? 0) - failed - progress,
		};
	});
}

export type DeploymentState = "running" | "progress" | "failed" | "superseded" | "other";

export const DEPLOYMENT_FILTERS: {
	value: Exclude<DeploymentState, "superseded" | "other">;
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

export function deploymentState(status: DeploymentStatus): DeploymentState {
	if (status === DeploymentStatus.SUPERSEDED) return "superseded";
	return DEPLOYMENT_FILTERS.find((f) => f.statuses.includes(status))?.value ?? "other";
}

/** The statuses a filter lists; empty for all of them. */
export function filterStatuses(filter: string): DeploymentStatus[] {
	return DEPLOYMENT_FILTERS.find((f) => f.value === filter)?.statuses ?? [];
}

export function deploymentCounts(counts: readonly DeploymentStatusCount[]): Map<DeploymentState, number> {
	const states = new Map<DeploymentState, number>();
	for (const c of counts) {
		const state = deploymentState(c.status);
		states.set(state, (states.get(state) ?? 0) + c.count);
	}
	return states;
}
