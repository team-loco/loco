import { type Deployment, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { deploymentImage, isInFlight } from "@/lib/deployment-utils";
import { readyMs, tsMs } from "@/lib/time";

const MINUTE_MS = 60_000;
/** How far apart two deployments of one clean commit may be and still be one rollout. */
const COMMIT_GAP_MS = 60 * MINUTE_MS;
/** The same for deployments that only share an image, or a commit with uncommitted changes. */
const LOOSE_GAP_MS = 10 * MINUTE_MS;

/** The deployments one action started: at most one per resource, newest first. */
export interface Rollout {
	id: string;
	deployments: Deployment[];
	/** Whether older deployments that were not loaded may belong to it. */
	cut: boolean;
}

/** What two deployments must share to be one rollout; undefined for one that joins nothing. */
function sharedBy(d: Deployment): { key: string; gapMs: number } | undefined {
	const who = d.requestedBy;
	const by = `${d.trigger.toString()}|${who?.type ?? ""}|${who?.id ?? ""}|${who?.name ?? ""}`;
	const commit = d.commit;
	if (commit !== undefined && commit.sha !== "") {
		// Two dirty trees of one commit can hold different code, so only a close pair is one rollout.
		const gapMs = commit.dirty ? LOOSE_GAP_MS : COMMIT_GAP_MS;
		return { key: `${commit.dirty ? "dirty" : "commit"}|${commit.sha}|${by}`, gapMs };
	}
	const image = deploymentImage(d);
	return image === "" ? undefined : { key: `image|${image}|${by}`, gapMs: LOOSE_GAP_MS };
}

/**
 * Groups deployments, newest first, into rollouts ordered by the time each shows, latest first. `more`
 * says that older deployments exist than the ones given.
 */
export function groupRollouts(newestFirst: readonly Deployment[], more: boolean): Rollout[] {
	const oldest = newestFirst.at(-1);
	const boundaryMs = tsMs(oldest?.createdAt);
	const open = new Map<string, { rollout: Rollout; resources: Set<string> }>();
	const rollouts: Rollout[] = [];
	for (const d of newestFirst) {
		const shared = sharedBy(d);
		const createdMs = tsMs(d.createdAt);
		const group = shared === undefined ? undefined : open.get(shared.key);
		const newResource = group !== undefined && !group.resources.has(d.resourceId);
		const withinGap = tsMs(group?.rollout.deployments.at(-1)?.createdAt) - createdMs <= (shared?.gapMs ?? 0);
		const joins = newResource && withinGap;
		const rollout = joins ? group.rollout : { id: d.id, deployments: [], cut: false };
		rollout.id = d.id;
		rollout.deployments.push(d);
		const nearBoundary = shared !== undefined && createdMs - boundaryMs <= shared.gapMs;
		rollout.cut = more && nearBoundary;
		if (joins) group.resources.add(d.resourceId);
		else {
			rollouts.push(rollout);
			if (shared !== undefined) open.set(shared.key, { rollout, resources: new Set([d.resourceId]) });
		}
	}
	return rollouts.toSorted((a, b) => shownMs(b) - shownMs(a));
}

/**
 * The deployment whose ready time is the rollout's: one still in flight, else the last to become ready.
 */
export function rolloutReady(rollout: Rollout): Deployment {
	const inFlight = rollout.deployments.find((d) => isInFlight(d.status));
	return inFlight ?? rollout.deployments.toSorted((a, b) => (readyMs(b) ?? 0) - (readyMs(a) ?? 0))[0]!;
}

/** The time a rollout is ordered by: its ready time, else when its newest deployment was created. */
function shownMs(rollout: Rollout): number {
	return readyMs(rolloutReady(rollout)) ?? tsMs(rollout.deployments[0]!.createdAt);
}

function failed(d: Deployment): boolean {
	return d.status === DeploymentStatus.FAILED || d.status === DeploymentStatus.DEGRADED;
}

/** Whether a deployment became ready, including one a later deployment has since replaced. */
function done(d: Deployment): boolean {
	if (d.status === DeploymentStatus.RUNNING) return true;
	return d.status === DeploymentStatus.SUPERSEDED && readyMs(d) !== undefined;
}

export function rolloutProgress(rollout: Rollout): { done: number; failed: number } {
	return {
		done: rollout.deployments.filter(done).length,
		failed: rollout.deployments.filter(failed).length,
	};
}

/** One status for the rollout: still going while any resource is, else the worst of the ends. */
export function rolloutStatus(rollout: Rollout): DeploymentStatus {
	const statuses = new Set(rollout.deployments.map((d) => d.status));
	const order = [
		DeploymentStatus.DEPLOYING,
		DeploymentStatus.BUILDING,
		DeploymentStatus.FAILED,
		DeploymentStatus.DEGRADED,
		DeploymentStatus.RUNNING,
		DeploymentStatus.SUPERSEDED,
	];
	return order.find((s) => statuses.has(s)) ?? DeploymentStatus.CANCELED;
}

function rank(d: Deployment): number {
	if (failed(d)) return 0;
	return isInFlight(d.status) ? 1 : 2;
}

export function failuresFirst(deployments: readonly Deployment[]): Deployment[] {
	return deployments.toSorted((a, b) => rank(a) - rank(b) || a.resourceName.localeCompare(b.resourceName));
}
