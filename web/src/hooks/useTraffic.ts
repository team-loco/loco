import type { Transport } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { keepPreviousData, useQuery } from "@tanstack/react-query";

import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { TRAFFIC_METRICS, trafficPoints } from "@/lib/traffic";

interface TrafficOptions {
	workspaceId: string;
	environmentId: string;
	resourceIds: string[];
	spanMs: number;
	priorEndMs: number;
}

function trafficQueryOptions(transport: Transport, options: TrafficOptions) {
	const current = TRAFFIC_METRICS.map((metric) => metricsQueryOptions(transport, { ...options, ...metric }));
	const prior = TRAFFIC_METRICS.map((metric) =>
		metricsQueryOptions(transport, { ...options, ...metric, endMs: options.priorEndMs }),
	);
	const refresh = metricsQueryOptions(transport, { ...options, ...TRAFFIC_METRICS[0] });
	return {
		queryKey: [...current, ...prior].map((query) => query.queryKey),
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const endMs = Date.now();
			const [currentSeries, priorResults] = await Promise.all([
				Promise.all(current.map(async (query) => await query.queryFn({ signal }))),
				Promise.allSettled(prior.map(async (query) => await query.queryFn({ signal }))),
			]);
			return {
				endMs,
				spanMs: options.spanMs,
				priorEndMs: options.priorEndMs,
				points: trafficPoints(currentSeries),
				priorPoints: trafficPoints(
					priorResults.map((result) => (result.status === "fulfilled" ? result.value : undefined)),
				),
			};
		},
		enabled: current.every((query) => query.enabled),
		staleTime: refresh.staleTime,
		refetchInterval: refresh.refetchInterval,
		placeholderData: keepPreviousData,
	};
}

export function useTraffic(options: TrafficOptions) {
	const query = useQuery(trafficQueryOptions(useTransport(), options));
	return {
		endMs: query.data?.endMs ?? 0,
		spanMs: query.data?.spanMs ?? options.spanMs,
		priorEndMs: query.data?.priorEndMs ?? options.priorEndMs,
		points: query.data?.points ?? [],
		priorPoints: query.data?.priorPoints ?? [],
		isLoading: query.isLoading,
		error: query.error,
		refetch: query.refetch,
	};
}
