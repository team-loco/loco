import { useTransport } from "@connectrpc/connect-query";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { TRAFFIC_METRICS, trafficPoints } from "@/lib/traffic";

export function useTraffic(options: {
	workspaceId: string;
	environmentId: string;
	resourceIds: string[];
	spanMs: number;
	endMs?: number;
	region?: string;
}) {
	const transport = useTransport();
	const client = useQueryClient();
	const [settled, setSettled] = useState({ ...options, updatedAt: 0 });
	const previous = useMemo(
		() =>
			TRAFFIC_METRICS.map((metric) =>
				client.getQueryData<MetricSeries[]>(metricsQueryOptions(transport, { ...settled, ...metric }).queryKey),
			),
		[client, transport, settled],
	);
	const results = useQueries({
		queries: TRAFFIC_METRICS.map((metric, index) => ({
			...metricsQueryOptions(transport, { ...options, ...metric }),
			placeholderData: previous[index],
		})),
	});
	const retaining = results.some((result) => result.isPlaceholderData);
	const isLoading = results.some((result) => result.isLoading);
	const updatedAt = Math.max(...results.map((result) => result.dataUpdatedAt));
	const next = { ...options, updatedAt };
	const changed = settled.spanMs !== next.spanMs || settled.endMs !== next.endMs || settled.updatedAt !== updatedAt;
	const ready = !retaining && !isLoading;
	if (ready && changed) setSettled(next);
	const displayed = retaining ? settled : next;
	return {
		spanMs: displayed.spanMs,
		endMs: displayed.endMs ?? displayed.updatedAt,
		points: trafficPoints(retaining ? previous : results.map((result) => result.data)),
		isLoading,
		error: results.find((result) => result.error !== null)?.error ?? null,
		refetch: async () => await Promise.all(results.map(async (result) => await result.refetch())),
	};
}
