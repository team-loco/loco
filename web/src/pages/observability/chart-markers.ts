import type { DeploymentBucket, DeploymentBucketEntry } from "@gen/loco/deployment/v1/deployment_pb";

import { deploySummaries, markerSpot, onlyDeployment } from "@/lib/deploy-markers";

import type { ChartMarker } from "./MetricChart";

/** A time chart's marker per bucket of deployments. */
export function chartMarkers(buckets: readonly DeploymentBucket[], nowMs: number): ChartMarker[] {
	return deploySummaries(buckets).map((s) => {
		const spot = markerSpot(s, nowMs);
		const only = onlyDeployment(s);
		const resources = [...new Set(s.deployments.map((d) => d.resource))];
		return {
			t: s.ms,
			...spot,
			titles: only !== undefined ? [only.resource, only.version] : resources.length > 0 ? resources : [spot.label],
			color: "var(--fg3)",
		};
	});
}

/** The lone deployment of the marker nearest `t`, within a fiftieth of the chart's window. */
export function deploymentNear(
	buckets: readonly DeploymentBucket[],
	t: number,
	windowMs: number,
): DeploymentBucketEntry | undefined {
	const near = buckets.find((b) => Math.abs(Number(b.meanCreatedAt?.seconds ?? 0) * 1000 - t) < windowMs * 0.02);
	return near?.deploymentCount === 1 ? near.deployments[0] : undefined;
}
