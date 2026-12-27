import { useTransport } from "@connectrpc/connect-query";
import type { Transport } from "@connectrpc/connect";
import { useQueries } from "@tanstack/react-query";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { TRAFFIC_COUNT_METRICS, trafficPoints } from "@/lib/traffic";

/** Which of the request, error and byte counts to read, and the response classes counted as errors. */
export interface TrafficCountOptions {
	workspaceId: string;
	environmentId: string;
	resourceIds: string[];
	spanMs: number;
	endMs?: number;
	enabled?: boolean;
	region?: string;
	/** Positions in TRAFFIC_COUNT_METRICS; all of them when unset. */
	metrics?: readonly number[];
	/** Response code classes counted as errors, such as "4"; 5xx when unset. */
	errorClasses?: readonly string[];
}

const ERRORS = 1;

/** One query per wanted count. */
export function trafficCountQueries(transport: Transport, options: TrafficCountOptions) {
	const { metrics = [...TRAFFIC_COUNT_METRICS.keys()], errorClasses, ...scope } = options;
	return metrics.map((i) => {
		const metric = TRAFFIC_COUNT_METRICS[i]!;
		if (i !== ERRORS || errorClasses === undefined) return metricsQueryOptions(transport, { ...scope, ...metric });
		const { metricName, aggregation } = metric;
		const attributeIn = [{ key: "envoy.response_code_class", values: [...errorClasses] }];
		return metricsQueryOptions(transport, { ...scope, metricName, aggregation, attributeIn });
	});
}

/** Per-bucket request, error and byte counts for the scope. */
export function useTrafficCounts(options: TrafficCountOptions) {
	const transport = useTransport();
	const results = useQueries({ queries: trafficCountQueries(transport, options) });
	const wanted = options.metrics ?? [...TRAFFIC_COUNT_METRICS.keys()];
	return {
		endMs: options.endMs ?? Math.max(...results.map((result) => result.dataUpdatedAt)),
		points: trafficPoints(TRAFFIC_COUNT_METRICS.map((_, i) => results[wanted.indexOf(i)]?.data)),
		isLoading: results.some((result) => result.isLoading),
		error: results.find((result) => result.error !== null)?.error ?? null,
		refetch: async () => await Promise.all(results.map(async (result) => await result.refetch())),
	};
}
