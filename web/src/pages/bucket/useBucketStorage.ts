import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, latestGauge } from "@/lib/bucket";
import { HOUR_MS } from "@/lib/obs-time";

const GAUGE_SPAN_MS = 6 * HOUR_MS;

/** What a bucket stores now. */
export interface BucketStorage {
	loading: boolean;
	sizeBytes: number | undefined;
	objects: number | undefined;
}

/** The bucket's stored size and object count from its usage gauges. */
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
	return {
		loading: size?.isLoading === true || objects?.isLoading === true,
		sizeBytes: latestGauge(size?.data),
		objects: latestGauge(objects?.data),
	};
}
