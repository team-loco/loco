import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { ObservabilityService, type RequestMetricBucket } from "@gen/loco/observability/v1/observability_pb";
import { stepSeconds } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

export interface RequestMetricsData {
	buckets: RequestMetricBucket[];
	startMs: number;
	endMs: number;
}

export function requestMetricsQueryOptions(
	transport: Transport,
	options: {
		workspaceId: string;
		environmentId: string;
		resourceIds: string[];
		spanMs: number;
		endMs?: number | undefined;
		regions?: string[];
		region?: string;
		combineResources?: boolean;
		readableResources?: boolean;
		enabled?: boolean;
	},
) {
	const { spanMs, endMs } = options;
	const input = {
		scope: { workspaceId: options.workspaceId, environmentId: options.environmentId, resourceIds: options.resourceIds },
		intervalSeconds: stepSeconds(spanMs),
		regions: options.regions ?? (options.region ? [options.region] : []),
		combineResources: options.combineResources ?? false,
		readableResources: options.readableResources ?? false,
	};
	const scopeReady = options.workspaceId !== "" && options.environmentId !== "";
	return {
		queryKey: [
			...createConnectQueryKey({
				schema: ObservabilityService.method.queryRequestMetrics,
				transport,
				cardinality: "finite",
				input,
			}),
			spanMs,
			endMs ?? null,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }): Promise<RequestMetricsData> => {
			const end = endMs ?? Date.now();
			const start = end - spanMs;
			const response = await createClient(ObservabilityService, transport).queryRequestMetrics(
				{
					...input,
					startTime: msToTimestamp(start),
					endTime: msToTimestamp(end),
				},
				{ signal },
			);
			return { buckets: response.buckets, startMs: start, endMs: end };
		},
		enabled: options.enabled !== false && scopeReady,
		staleTime: 60_000,
		refetchInterval: endMs === undefined ? 60_000 : (false as const),
	};
}
