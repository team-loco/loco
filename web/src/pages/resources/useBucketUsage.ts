import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";

import { metricsQueryOptions, requestMetricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, OUTCOME_ATTRIBUTE, latestGauge } from "@/lib/bucket";
import { HOUR_MS, stepSeconds } from "@/lib/obs-time";

import { type BucketUsage, latestP95, requestRates } from "./bucket-row";

export interface BucketUsages {
	usage: ReadonlyMap<string, BucketUsage>;
	loading: boolean;
	failed: boolean;
}

/** The usage of no buckets. */
export const NO_BUCKET_USAGE: BucketUsages = { usage: new Map(), loading: false, failed: false };

/** The usage of the given buckets in one environment: one metrics batch per metric and one gateway read per bucket. */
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
	const [size, objects, requests] = useQueries({
		queries: [
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.sizeBytes, aggregation: "last" }),
			metricsQueryOptions(transport, { ...common, metricName: BUCKET_METRICS.objects, aggregation: "last" }),
			metricsQueryOptions(transport, {
				...common,
				metricName: BUCKET_METRICS.requests,
				aggregation: "rate",
				groupByAttribute: OUTCOME_ATTRIBUTE,
			}),
		],
	});
	const gateway = useQueries({
		queries: resourceIds.map((resourceId) =>
			requestMetricsQueryOptions(transport, {
				workspaceId,
				environmentId,
				resourceId,
				spanMs: HOUR_MS,
				intervalSeconds: stepSeconds(HOUR_MS),
			}),
		),
	});
	const usage = new Map(
		resourceIds.map((id, i) => [
			id,
			{
				sizeBytes: latestGauge(size.data, id),
				objects: latestGauge(objects.data, id),
				requests: requestRates(requests.data, id),
				p95Ms: latestP95(gateway[i]?.data),
			},
		]),
	);
	const queries = [size, objects, requests, ...gateway];
	return {
		usage,
		loading: queries.some((q) => q.isLoading),
		failed: queries.some((q) => q.isError),
	};
}
