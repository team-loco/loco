import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { TRAFFIC_COUNT_METRICS, trafficPoints } from "@/lib/traffic";

/** Per-bucket request, error and byte counts for the scope. */
export function useTrafficCounts(options: {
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
		queries: TRAFFIC_COUNT_METRICS.map((metric) => metricsQueryOptions(transport, { ...options, ...metric })),
	});
	return {
		endMs: options.endMs ?? Math.max(...results.map((result) => result.dataUpdatedAt)),
		points: trafficPoints(results.map((result) => result.data)),
		isLoading: results.some((result) => result.isLoading),
		error: results.find((result) => result.error !== null)?.error ?? null,
		refetch: async () => await Promise.all(results.map(async (result) => await result.refetch())),
	};
}
