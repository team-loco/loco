import { useTransport } from "@connectrpc/connect-query";
import { useQueries, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { failedRead } from "@/hooks/useHeldError";
import { metricsQueryOptions, requestMetricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, latestGauge } from "@/lib/bucket";
import { HOUR_MS, stepSeconds } from "@/lib/obs-time";

import { type BucketUsage, latestP95, requestRates } from "./bucket-row";

export interface BucketUsages {
	usage: ReadonlyMap<string, BucketUsage>;
	loading: boolean;
	/** The size and object counts failed to load. */
	sizeFailed: boolean;
	/** The request rates and latencies failed to load. */
	requestsFailed: boolean;
}

/** The usage of no buckets. */
export const NO_BUCKET_USAGE: BucketUsages = {
	usage: new Map(),
	loading: false,
	sizeFailed: false,
	requestsFailed: false,
};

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
	const sizeData = size.data;
	const objectsData = objects.data;
	const gatewayData = gateway.data;
	const gatewayUpdatedMs = gateway.dataUpdatedAt;
	const idsKey = resourceIds.join(",");
	const usage = useMemo(
		() =>
			new Map(
				idsKey === ""
					? []
					: idsKey.split(",").map((id) => [
							id,
							{
								sizeBytes: latestGauge(sizeData, id),
								objects: latestGauge(objectsData, id),
								requests: requestRates(gatewayData, id, intervalSeconds, { endMs: gatewayUpdatedMs, spanMs: HOUR_MS }),
								p95Ms: latestP95(gatewayData, id),
							},
						]),
			),
		[idsKey, sizeData, objectsData, gatewayData, gatewayUpdatedMs, intervalSeconds],
	);
	return {
		usage,
		loading: [size, objects, gateway].some((q) => q.isLoading && !failedRead(q)),
		sizeFailed: failedRead(size) || failedRead(objects),
		requestsFailed: failedRead(gateway),
	};
}
