import { useTransport } from "@connectrpc/connect-query";
import { useQueries, useQuery } from "@tanstack/react-query";

import { metricsQueryOptions, requestMetricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, latestGauge } from "@/lib/bucket";
import { HOUR_MS, stepSeconds } from "@/lib/obs-time";

import { type BucketUsage, latestP95, requestRates } from "./bucket-row";

export interface BucketUsages {
	usage: ReadonlyMap<string, BucketUsage>;
	loading: boolean;
	failed: boolean;
}

/** The usage of no buckets. */
export const NO_BUCKET_USAGE: BucketUsages = { usage: new Map(), loading: false, failed: false };

/** The usage of the given buckets in one environment: one gauge batch per metric and one request-metrics read. */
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
	const intervalSeconds = stepSeconds(HOUR_MS);
	const [size, objects] = useQueries({
		queries: [
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.sizeBytes, aggregation: "max" }),
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.objects, aggregation: "max" }),
		],
	});
	const gateway = useQuery(
		requestMetricsQueryOptions(transport, {
			workspaceId,
			environmentId,
			resourceIds,
			spanMs: HOUR_MS,
			intervalSeconds,
			enabled: resourceIds.length > 0,
		}),
	);
	const usage = new Map(
		resourceIds.map((id) => [
			id,
			{
				sizeBytes: latestGauge(size.data, id),
				objects: latestGauge(objects.data, id),
				requests: requestRates(gateway.data, id, intervalSeconds),
				p95Ms: latestP95(gateway.data, id),
			},
		]),
	);
	const queries = [size, objects, gateway];
	return {
		usage,
		loading: queries.some((q) => q.isLoading),
		failed: queries.some((q) => q.isError),
	};
}
