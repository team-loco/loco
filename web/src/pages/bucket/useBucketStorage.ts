import { useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { listBucketObjects } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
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

/** The bucket's stored size and object count from its usage gauges, which trail writes by minutes; a zero counts only once a listing finds the bucket empty. */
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
	const counted = latestGauge(objects?.data);
	const listing = useQuery(
		listBucketObjects,
		{ resourceId: resource.id, environmentId, pageSize: 1 },
		{ enabled: counted === 0 },
	);
	const empty = listing.data?.objects.length === 0 && listing.data.folders.length === 0;
	const known = counted !== 0 || empty;
	return {
		loading: size?.isLoading === true || objects?.isLoading === true || listing.isLoading,
		sizeBytes: known ? latestGauge(size?.data) : undefined,
		objects: known ? counted : undefined,
	};
}
