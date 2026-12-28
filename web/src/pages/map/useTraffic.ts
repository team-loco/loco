import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import { useHeldError } from "@/hooks/useHeldError";
import { trafficCountQueries } from "@/hooks/useTrafficCounts";
import { maybeTsMs, msToTimestamp } from "@/lib/time";
import { trafficPoints, trafficTotals, type TrafficWindow } from "@/lib/traffic";

import { INTERNET, publicIds, type MapNode, type TrafficEdge } from "./graph";
import type { MapScope } from "./useServiceMap";

/** How far back traffic is asked for; a busy environment is read only over the newest part of it. */
const RANGE_MS = 86_400_000;
const POLL_MS = 60_000;
/** The positions of the request and error counts in the traffic count metrics. */
const COUNTS = [0, 1];

/** What a read of the traffic found. A call it has no line for was not seen in `period`. */
export type Traffic = { state: "tooMuch" } | { state: "read"; period: TrafficWindow | undefined; edges: TrafficEdge[] };

/**
 * The calls seen between the nodes, from traces, and from the internet to the public ones, from their request
 * metrics over the same period. Reads at most once a minute, and only while `enabled`.
 */
export function useTraffic(
	{ workspaceId, environmentId }: MapScope,
	nodes: readonly MapNode[] | undefined,
	enabled: boolean,
) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const resourceIds = (nodes ?? []).map((node) => node.id).toSorted();
	const reached = publicIds(nodes ?? [], environmentId).toSorted();

	const internetEdges = async ({ startMs, endMs }: TrafficWindow): Promise<TrafficEdge[]> => {
		if (reached.length === 0) return [];
		const queries = trafficCountQueries(transport, {
			workspaceId,
			environmentId,
			resourceIds: reached,
			spanMs: endMs - startMs,
			endMs,
			metrics: COUNTS,
		});
		// The period is new on each read, so nothing reads these answers again.
		const series = await Promise.all(queries.map(async (q) => await queryClient.query({ ...q, gcTime: 0 })));
		const points = trafficPoints(series);
		const [requests, errors] = [trafficTotals(points, "requests"), trafficTotals(points, "errors")];
		return reached.flatMap((to): TrafficEdge[] => {
			const count = requests.get(to) ?? 0;
			if (count === 0) return [];
			return [{ kind: "traffic", from: INTERNET, to, failing: (errors.get(to) ?? 0) * 2 > count }];
		});
	};

	const read = async (signal: AbortSignal): Promise<Traffic> => {
		const now = Date.now();
		const response = await createClient(ObservabilityService, transport).queryServiceMap(
			{
				scope: { workspaceId, environmentId, resourceIds },
				startTime: msToTimestamp(now - RANGE_MS),
				endTime: msToTimestamp(now),
			},
			{ signal },
		);
		if (response.tooMuchTraffic) return { state: "tooMuch" };
		const [startMs, endMs] = [maybeTsMs(response.readStartTime), maybeTsMs(response.readEndTime)];
		if (startMs === undefined || endMs === undefined) return { state: "read", period: undefined, edges: [] };
		const period = { startMs, endMs };
		const calls = response.lines.map((line): TrafficEdge => ({
			kind: "traffic",
			from: line.callerResourceId,
			to: line.calleeResourceId,
			failing: line.mostlyFailed,
		}));
		return { state: "read", period, edges: [...calls, ...(await internetEdges(period))] };
	};

	const query = useQuery({
		queryKey: ["service-map-traffic", workspaceId, environmentId, resourceIds, reached],
		queryFn: async ({ signal }) => await read(signal),
		// With no resources named the API would read every one.
		enabled: enabled && resourceIds.length > 0,
		staleTime: POLL_MS,
		refetchInterval: POLL_MS,
	});
	const error = useHeldError(query.error, query.isFetching);
	return { traffic: query.data, error, refetch: query.refetch };
}

/** The traffic lines between the nodes on the map. */
export function trafficEdges(traffic: Traffic | undefined, nodes: readonly MapNode[]): TrafficEdge[] {
	if (traffic?.state !== "read") return [];
	const drawn = new Set([INTERNET, ...nodes.map((node) => node.id)]);
	return traffic.edges.filter(({ from, to }) => drawn.has(from) && drawn.has(to));
}
