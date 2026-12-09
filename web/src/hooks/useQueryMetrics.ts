import { useEffect, useEffectEvent, useRef } from "react";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { MetricGroup, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { stepSeconds } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

import { observabilityMethod, observabilityService, scopedRequest, scopeReady } from "./observability-scope";

const REFRESH_MS = 60_000;

interface UseQueryMetricsOptions {
	workspaceId: string;
	installation?: boolean;
	resourceIds: string[];
	spanMs: number;
	/** Bucket width in seconds; defaults to a step that gives about 60 points over the span. */
	intervalSeconds?: number;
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
	/** Splits the series by one data point attribute; each series carries it in its labels. */
	groupByAttribute?: string;
	attributeIn?: { key: string; values: string[] }[];
	enabled?: boolean;
}
export function metricsQueryOptions(transport: Transport, options: UseQueryMetricsOptions) {
	const {
		spanMs,
		endMs,
		liveEndMs,
		metricName,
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
		groupByAttribute = "",
		attributeIn = [],
		enabled = true,
	} = options;
	const service = observabilityService(options);
	const params = {
		metricName,
		region,
		aggregation,
		attributes,
		combineResources,
		sumPods,
		byRegion,
		regions,
		attributeIn,
		groupByAttribute,
		intervalSeconds: options.intervalSeconds ?? stepSeconds(spanMs),
	};
	const serviceOnly = options.installation === true ? { groupBy, topGroups } : { byPod, readableResources };
	return {
		queryKey: [
			...createConnectQueryKey({
				schema: observabilityMethod(options, "queryMetrics"),
				transport,
				cardinality: "finite",
				input: { ...scopedRequest(options, params), ...serviceOnly },
			}),
			spanMs,
			endMs ?? null,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const end = endMs ?? liveEndMs ?? Date.now();
			const range = { startTime: msToTimestamp(end - spanMs), endTime: msToTimestamp(end) };
			const response = await createClient(service, transport).queryMetrics(
				{ ...scopedRequest(options, { ...params, ...range }), ...serviceOnly },
				{ signal },
			);
			return response.series;
		},
		enabled: enabled && scopeReady(options),
		staleTime: REFRESH_MS,
		refetchInterval: endMs === undefined && liveEndMs === undefined ? REFRESH_MS : (false as const),
	};
}

interface RequestMetricsOptions {
	workspaceId: string;
	environmentId: string;
	resourceIds: readonly string[];
	spanMs: number;
	intervalSeconds: number;
	enabled?: boolean;
}

/** The gateway access log's request buckets of the resources over the last `spanMs`, every path merged, one set per resource and region. */
export function requestMetricsQueryOptions(transport: Transport, options: RequestMetricsOptions) {
	const { workspaceId, environmentId, spanMs, intervalSeconds, enabled = true } = options;
	const resourceIds = [...options.resourceIds];
	return {
		queryKey: [
			...createConnectQueryKey({
				schema: ObservabilityService.method.queryRequestMetrics,
				transport,
				cardinality: "finite",
				input: { workspaceId, environmentId, resourceIds, intervalSeconds, combinePaths: true },
			}),
			spanMs,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const end = Date.now();
			const response = await createClient(ObservabilityService, transport).queryRequestMetrics(
				{
					workspaceId,
					environmentId,
					resourceIds,
					startTime: msToTimestamp(end - spanMs),
					endTime: msToTimestamp(end),
					intervalSeconds,
					combinePaths: true,
				},
				{ signal },
			);
			return response.buckets;
		},
		enabled: enabled && workspaceId !== "" && environmentId !== "" && resourceIds.length > 0,
		staleTime: REFRESH_MS,
		refetchInterval: REFRESH_MS,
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
