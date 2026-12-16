import { useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, configuredBucket, latestGauge } from "@/lib/bucket";
import { HOUR_MS } from "@/lib/obs-time";

const GAUGE_SPAN_MS = 6 * HOUR_MS;

/** What a bucket stores now and the most it may store. */
export interface BucketStorage {
	loading: boolean;
	sizeBytes: number | undefined;
	objects: number | undefined;
	/** The size limit in force: the bucket's own, else the platform's; undefined when the platform's could not be read. */
	limitBytes: bigint | undefined;
	/** Whether the platform's limit, needed when the bucket has none of its own, is loading. */
	limitLoading: boolean;
	/** The platform's limit, which a bucket without its own takes; undefined until read. */
	platformLimitBytes: bigint | undefined;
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
	const config = useQuery(getConfig, {});
	const platform = config.data?.bucketMaxSizeBytes;
	return {
		loading: size?.isLoading === true || objects?.isLoading === true,
		sizeBytes: latestGauge(size?.data),
		objects: latestGauge(objects?.data),
		limitBytes: own ?? platform,
		limitLoading: own === undefined && config.isPending,
		platformLimitBytes: platform,
	};
}
