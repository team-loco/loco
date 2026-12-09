import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS } from "@/lib/bucket";
import { HOUR_MS } from "@/lib/obs-time";
import { latestTraffic, trafficPoints, trafficSeries } from "@/lib/traffic";

import { latestGauge, type BucketUsage } from "./bucket-row";

export interface BucketUsages {
	usage: ReadonlyMap<string, BucketUsage>;
	loading: boolean;
	failed: boolean;
}

/** The usage of the given buckets in one environment, read in one batch per metric. */
export function useBucketUsage(workspaceId: string, environmentId: string, bucketIds: readonly string[]): BucketUsages {
	const transport = useTransport();
	const resourceIds = bucketIds.toSorted();
	const common = {
		workspaceId,
		environmentId,
		resourceIds,
		spanMs: HOUR_MS,
		enabled: resourceIds.length > 0,
	};
	const [size, objects, requests, latency] = useQueries({
		queries: [
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.sizeBytes }),
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.objects }),
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.requests, aggregation: "rate" }),
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.latency, aggregation: "p95" }),
		],
	});
	const points = trafficPoints([requests.data, undefined, undefined, latency.data]);
	const usage = new Map(
		resourceIds.map((id) => [
			id,
			{
				sizeBytes: latestGauge(size.data, id),
				objects: latestGauge(objects.data, id),
				requests: trafficSeries(points, "requests", id),
				p95Ms: latestTraffic(points, id)?.latency,
			},
		]),
	);
	const queries = [size, objects, requests, latency];
	return {
		usage,
		loading: queries.some((q) => q.isLoading),
		failed: queries.some((q) => q.isError),
	};
}
