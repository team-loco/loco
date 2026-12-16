import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { currentDeploymentOptions } from "@/hooks/useWorkspaceDeployments";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, configuredBucket, latestGauge } from "@/lib/bucket";
import { getBucketSpec } from "@/lib/deployment-utils";
import { HOUR_MS } from "@/lib/obs-time";

const GAUGE_SPAN_MS = 6 * HOUR_MS;

/** What a bucket stores now and the most it may store. */
export interface BucketStorage {
	loading: boolean;
	sizeBytes: number | undefined;
	objects: number | undefined;
	/** The size limit in force: the bucket's own, else the one its current deployment carries; undefined when neither is known. */
	limitBytes: bigint | undefined;
	/** Whether the limit may still come from the current deployment, which is loading. */
	limitLoading: boolean;
	/** Whether the current deployment, the only other source of the limit, could not be read. */
	limitFailed: boolean;
}

/** The bucket's stored size and object count from its usage gauges, and the size limit in force. */
export function useBucketStorage(resource: Resource, environmentId: string): BucketStorage {
	const transport = useTransport();
	const [size, objects] = useQueries({
		queries: [BUCKET_METRICS.sizeBytes, BUCKET_METRICS.objects].map((metricName) =>
			metricsQueryOptions(transport, {
				workspaceId: resource.workspaceId,
				environmentId,
				resourceIds: [resource.id],
				spanMs: GAUGE_SPAN_MS,
				metricName,
				aggregation: "max",
			}),
		),
	});
	const own = configuredBucket(resource, environmentId)?.maxSizeBytes;
	const deploymentIds = new Set(
		resource.environmentStatuses
			.filter((status) => status.environmentId === environmentId)
			.flatMap((status) => status.regions.map((region) => region.deploymentId))
			.filter((id) => id !== ""),
	);
	const deployments = useQueries({
		queries: [...deploymentIds].map((id) => ({
			...currentDeploymentOptions(transport, id),
			enabled: own === undefined,
		})),
	});
	const deployed = deployments.flatMap((query) => {
		const deployment = query.data?.deployment;
		return deployment === undefined ? [] : (getBucketSpec(deployment)?.maxSizeBytes ?? []);
	})[0];
	return {
		loading: size?.isLoading === true || objects?.isLoading === true,
		sizeBytes: latestGauge(size?.data),
		objects: latestGauge(objects?.data),
		limitBytes: own ?? deployed,
		limitLoading: own === undefined && deployments.some((query) => query.isPending),
		limitFailed: own === undefined && deployed === undefined && deployments.some((query) => query.isError),
	};
}
