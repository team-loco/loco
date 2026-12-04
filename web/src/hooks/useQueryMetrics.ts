import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { useEffect, useEffectEvent, useRef } from "react";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { MetricGroup, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { stepSeconds } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

import { scopeReady } from "./observability-scope";

const REFRESH_MS = 60_000;

interface UseQueryMetricsOptions {
	workspaceId: string;
	installation?: boolean;
	resourceIds: string[];
	spanMs: number;
	endMs?: number | undefined;
	liveEndMs?: number;
	metricName: string;
	environmentId: string;
	region?: string;
	aggregation?: string;
	attributes?: Record<string, string>;
	byPod?: boolean;
	combineResources?: boolean;
	sumPods?: boolean;
	byRegion?: boolean;
	readableResources?: boolean;
	regions?: string[];
	groupBy?: MetricGroup;
	topGroups?: number;
	attributeIn?: { key: string; values: string[] }[];
	enabled?: boolean;
}
export function metricsQueryOptions(
	transport: Transport,
	{
		workspaceId,
		installation = false,
		resourceIds,
		spanMs,
		endMs,
		liveEndMs,
		metricName,
		environmentId,
		region = "",
		aggregation = "avg",
		attributes = {},
		byPod = false,
		combineResources = false,
		sumPods = false,
		byRegion = false,
		readableResources = false,
		regions = [],
		groupBy = MetricGroup.UNSPECIFIED,
		topGroups = 0,
		attributeIn = [],
		enabled = true,
	}: UseQueryMetricsOptions,
) {
	const service = installation ? ObservabilityAdminService : ObservabilityService;
	const input = {
		...(installation ? { groupBy, topGroups } : { workspaceId, environmentId, resourceIds, byPod, readableResources }),
		metricName,
		region,
		aggregation,
		attributes,
		combineResources,
		sumPods,
		byRegion,
		regions,
		attributeIn,
		intervalSeconds: stepSeconds(spanMs),
	};
	return {
		queryKey: [
			...(installation
				? createConnectQueryKey({
						schema: ObservabilityAdminService.method.queryMetrics,
						transport,
						cardinality: "finite",
						input,
					})
				: createConnectQueryKey({
						schema: ObservabilityService.method.queryMetrics,
						transport,
						cardinality: "finite",
						input,
					})),
			spanMs,
			endMs ?? null,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const end = endMs ?? liveEndMs ?? Date.now();
			const response = await createClient(service, transport).queryMetrics(
				{
					...input,
					startTime: msToTimestamp(end - spanMs),
					endTime: msToTimestamp(end),
				},
				{ signal },
			);
			return response.series;
		},
		enabled: enabled && scopeReady({ workspaceId, environmentId, installation }),
		staleTime: REFRESH_MS,
		refetchInterval: endMs === undefined && liveEndMs === undefined ? REFRESH_MS : (false as const),
	};
}

/** Advances related live queries together while keeping their successful data in the same scope cache. */
export function useMetricQueries(transport: Transport, options: UseQueryMetricsOptions[], liveEndMs: number) {
	const queryClient = useQueryClient();
	const queries = options.map((option) => metricsQueryOptions(transport, { ...option, liveEndMs }));
	const results = useQueries({ queries });
	const previousRef = useRef(liveEndMs);
	const refresh = useEffectEvent(() => {
		queries.forEach((query, index) => {
			if (query.enabled && options[index]?.endMs === undefined) {
				void queryClient
					.cancelQueries({ queryKey: query.queryKey, exact: true })
					.then(async () => await results[index]?.refetch());
			}
		});
	});
	useEffect(() => {
		if (previousRef.current === liveEndMs) return;
		previousRef.current = liveEndMs;
		refresh();
	}, [liveEndMs]);
	return results;
}
