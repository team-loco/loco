import { useTransport } from "@connectrpc/connect-query";
import { useQueries, useQuery } from "@tanstack/react-query";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { TRAFFIC_METRICS, trafficPoints, requestMetricSeries } from "@/lib/traffic";

import { requestMetricsQueryOptions } from "./useRequestMetrics";
import { stepSeconds } from "@/lib/obs-time";

export function useTraffic(options: {
	workspaceId: string;
	environmentId: string;
	resourceIds: string[];
	spanMs: number;
	endMs?: number;
	enabled?: boolean;
	region?: string;
}) {
	const transport = useTransport();
	const results = useQueries({
		queries: TRAFFIC_METRICS.map((metric) => metricsQueryOptions(transport, { ...options, ...metric })),
	});
	const requests = useQuery(requestMetricsQueryOptions(transport, options));
	const data = requests.data;
	const countSeries = (["requests", "serverErrors"] as const).map((field) =>
		data === undefined
			? undefined
			: requestMetricSeries(data.buckets, field, stepSeconds(options.spanMs) * 1000, data, true),
	);
	const all = [requests, ...results];
	return {
		endMs: options.endMs ?? Math.max(...results.map((result) => result.dataUpdatedAt)),
		points: trafficPoints([...countSeries, ...results.map((result) => result.data)], data?.buckets),
		isLoading: all.some((result) => result.isLoading),
		error: all.find((result) => result.error !== null)?.error ?? null,
		refetch: async () => await Promise.all(all.map(async (result) => await result.refetch())),
	};
}
