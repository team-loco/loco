import type { Activity, Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { deploymentProblem } from "@/lib/deployment-utils";

export function mergeActivity(previous: Activity[], incoming: Activity[]): Activity[] {
	return [...new Map([...previous, ...incoming].map((entry) => [entry.seq, entry])).values()].toSorted((a, b) =>
		a.seq < b.seq ? -1 : a.seq > b.seq ? 1 : 0,
	);
}

export function deploymentEnded(deployment: Deployment): boolean {
	return deployment.status === DeploymentStatus.CANCELED || deployment.status === DeploymentStatus.SUPERSEDED;
}

/** The deployment's status and its placements' statuses, which change the resource's region statuses and history rows. */
export function statusKey(deployment: Deployment): string {
	return [deployment.status, ...deployment.placements.map((p) => `${p.region}=${p.status.toString()}`)].join(",");
}

export function deploymentMessage(deployment: Deployment): string {
	return deploymentProblem(deployment)?.message ?? "";
}

const watched = new Map<string, number>();
const listeners = new Set<() => void>();
let watchedIds: ReadonlySet<string> = new Set();

function publishWatched() {
	const ids = new Set(watched.keys());
	if (ids.size === watchedIds.size && [...ids].every((id) => watchedIds.has(id))) return;
	watchedIds = ids;
	for (const listener of listeners) listener();
}

/** Records that a stream is delivering the deployment; the returned function records that it stopped. */
export function markWatched(deploymentId: string): () => void {
	watched.set(deploymentId, (watched.get(deploymentId) ?? 0) + 1);
	publishWatched();
	return () => {
		const count = (watched.get(deploymentId) ?? 1) - 1;
		if (count === 0) watched.delete(deploymentId);
		else watched.set(deploymentId, count);
		publishWatched();
	};
}

export function subscribeWatched(listener: () => void): () => void {
	listeners.add(listener);
	return () => {
		listeners.delete(listener);
	};
}

/** The deployments a stream is delivering now, by ID. */
export function watchedDeployments(): ReadonlySet<string> {
	return watchedIds;
}
