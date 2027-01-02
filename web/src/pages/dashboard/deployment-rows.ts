import {
	type DeploymentBucket,
	DeploymentStatus,
	type DeploymentStatusCount,
} from "@gen/loco/deployment/v1/deployment_pb";

import { deploymentPhaseStyle, statusColor } from "@/components/design/StatusBadge";
import { isInFlight } from "@/lib/deployment-utils";

/** How many of the newest deployments are grouped into rollouts, the API's largest page. */
export const DEPLOYMENT_LOAD = 200;
export const ALL_DEPLOYMENTS = "all";
export const HALF_HOUR_MS = 30 * 60_000;
/** The half hours charted: the last 24 hours and the one in progress. */
export const ACTIVITY_BARS = 49;

/** The charted window that ends with the half hour containing `nowMs`. */
export function activityWindow(nowMs: number): { startMs: number; endMs: number } {
	const endMs = Math.floor(nowMs / HALF_HOUR_MS) * HALF_HOUR_MS + HALF_HOUR_MS;
	return { startMs: endMs - ACTIVITY_BARS * HALF_HOUR_MS, endMs };
}

/** A state takes the colour, and unless `label` names it the word, of the badge of its `badge` status. */
function stateOf<V extends string>(
	value: V,
	badge: DeploymentStatus,
	statuses = [badge],
	label = deploymentPhaseStyle(badge).label,
) {
	return { value, label, color: statusColor(deploymentPhaseStyle(badge).glyph), statuses };
}

const RUNNING = stateOf("running", DeploymentStatus.RUNNING);
const IN_PROGRESS = stateOf(
	"progress",
	DeploymentStatus.DEPLOYING,
	Object.values(DeploymentStatus).filter((s): s is DeploymentStatus => typeof s !== "string" && isInFlight(s)),
	"In progress",
);
const FAILED = stateOf("failed", DeploymentStatus.FAILED, [DeploymentStatus.FAILED, DeploymentStatus.DEGRADED]);

/** The states deployments count under, in the order a chart bar stacks them from the top. */
export const DEPLOYMENT_STATES = [
	FAILED,
	IN_PROGRESS,
	RUNNING,
	stateOf("superseded", DeploymentStatus.SUPERSEDED),
	stateOf("canceled", DeploymentStatus.CANCELED),
];

export type DeploymentState = (typeof DEPLOYMENT_STATES)[number]["value"];

export const DEPLOYMENT_FILTERS = [RUNNING, IN_PROGRESS, FAILED];

/** One half hour of deployments, counted by state. */
export interface ActivityBar {
	startMs: number;
	counts: ReadonlyMap<DeploymentState, number>;
}

/** Buckets of a window that started `passed` half hours earlier, numbered for the window that starts now. */
export function shiftBuckets(buckets: readonly DeploymentBucket[], passed: number): DeploymentBucket[] {
	return buckets.map((b) => ({ ...b, index: b.index - passed })).filter((b) => b.index >= 0);
}

/** How tall a state of a bar is: the whole bar is the square root of its total, split by count. */
export function barHeight({ counts }: ActivityBar, state: DeploymentState): number {
	const total = [...counts.values()].reduce((sum, count) => sum + count, 0);
	return total === 0 ? 0 : (counts.get(state) ?? 0) / Math.sqrt(total);
}

/** The charted half hours, counting the deployments a filter lists. */
export function activityBars(buckets: readonly DeploymentBucket[], startMs: number, filter: string): ActivityBar[] {
	const statuses = filterStatuses(filter);
	const byIndex = new Map(buckets.map((bucket) => [bucket.index, bucket]));
	return Array.from({ length: ACTIVITY_BARS }, (_, index) => ({
		startMs: startMs + index * HALF_HOUR_MS,
		counts: deploymentCounts(
			(byIndex.get(index)?.statusCounts ?? []).filter((c) => statuses.length === 0 || statuses.includes(c.status)),
		),
	}));
}

export function deploymentState(status: DeploymentStatus): DeploymentState | undefined {
	return DEPLOYMENT_STATES.find((s) => s.statuses.includes(status))?.value;
}

/** The statuses a filter lists; empty for all of them. */
export function filterStatuses(filter: string): DeploymentStatus[] {
	return DEPLOYMENT_FILTERS.find((f) => f.value === filter)?.statuses ?? [];
}

export function deploymentCounts(counts: readonly DeploymentStatusCount[]): Map<DeploymentState, number> {
	const states = new Map<DeploymentState, number>();
	for (const c of counts) {
		const state = deploymentState(c.status);
		if (state !== undefined) states.set(state, (states.get(state) ?? 0) + c.count);
	}
	return states;
}
