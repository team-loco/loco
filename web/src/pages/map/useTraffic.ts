import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import { useHeldError } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { trafficCountQueries } from "@/hooks/useTrafficCounts";
import { maybeTsMs, msToTimestamp } from "@/lib/time";
import { trafficPoints, trafficTotals, type TrafficWindow } from "@/lib/traffic";

import { INTERNET, publicIds, type MapNode, type TrafficEdge } from "./graph";
import type { MapScope } from "./useServiceMap";

/** How far back traffic is asked for; a busy environment is read only over the newest part of it. */
const RANGE_MS = 86_400_000;
const POLL_MS = 5 * 60_000;
/** The most resources one read names. */
const NAMED_MAX = 100;
/** The positions of the request and error counts in the traffic count metrics. */
const COUNTS = [0, 1];

/** What a read of the traffic found. A call it has no line for was not seen in `period`. */
export type Traffic =
	| { state: "tooMuch" }
	| { state: "read"; period: TrafficWindow | undefined; edges: TrafficEdge[]; internetError?: unknown };

/**
 * The calls seen between the nodes, from traces, and from the internet to each public one, marked failing by
 * their request metrics over the same period. Reads at most once in five minutes, and only while `enabled`. A caller
 * who reads the whole workspace names no resource; `left` counts the resources another caller's read leaves out.
 */
export function useTraffic(
	{ orgId, workspaceId, environmentId }: MapScope,
	nodes: readonly MapNode[] | undefined,
	enabled: boolean,
) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const whole = grants === "workspace";
	const drawn = (nodes ?? []).map((node) => node.id).toSorted();
	const named = whole ? [] : drawn.slice(0, NAMED_MAX);
	const left = whole ? 0 : drawn.length - named.length;
	const reached = publicIds(nodes ?? [], environmentId)
		.filter((id) => whole || named.includes(id))
		.toSorted();

	const fromInternet = (failing: (id: string) => boolean = () => false): TrafficEdge[] =>
		reached.map((to) => ({ kind: "traffic", from: INTERNET, to, failing: failing(to) }));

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
		return fromInternet((to) => (errors.get(to) ?? 0) * 2 > (requests.get(to) ?? 0));
	};

	const read = async (signal: AbortSignal): Promise<Traffic> => {
		const now = Date.now();
		const response = await createClient(ObservabilityService, transport).queryServiceMap(
			{
				scope: { workspaceId, environmentId, resourceIds: named },
				startTime: msToTimestamp(now - RANGE_MS),
				endTime: msToTimestamp(now),
			},
			{ signal },
		);
		if (response.tooMuchTraffic) return { state: "tooMuch" };
		const [startMs, endMs] = [maybeTsMs(response.readStartTime), maybeTsMs(response.readEndTime)];
		if (startMs === undefined || endMs === undefined)
			return { state: "read", period: undefined, edges: fromInternet() };
		const period = { startMs, endMs };
		const calls = response.lines.map((line): TrafficEdge => ({
			kind: "traffic",
			from: line.callerResourceId,
			to: line.calleeResourceId,
			failing: line.mostlyFailed,
		}));
		try {
			return { state: "read", period, edges: [...calls, ...(await internetEdges(period))] };
		} catch (internetError) {
			return { state: "read", period, edges: [...calls, ...fromInternet()], internetError };
		}
	};

	const query = useQuery({
		queryKey: ["service-map-traffic", workspaceId, environmentId, named, reached],
		queryFn: async ({ signal }) => await read(signal),
		enabled: grants !== undefined && drawn.length > 0,
		// Off screen there is no subscriber, so nothing reads or polls.
		subscribed: enabled,
		staleTime: POLL_MS,
		refetchInterval: POLL_MS,
		// A failed read waits for the next poll or the Retry button.
		retryOnMount: false,
		refetchOnMount: ({ state }) => state.status !== "error" || Date.now() - state.errorUpdatedAt >= POLL_MS,
		refetchOnWindowFocus: false,
		refetchOnReconnect: false,
		// The lines stand while a changed set of resources is read, within one environment.
		placeholderData: (previous, last) =>
			last?.queryKey[1] === workspaceId && last.queryKey[2] === environmentId ? previous : undefined,
	});
	const error = useHeldError(query.error, query.isFetching);
	return { traffic: query.data, error, left, refetch: query.refetch };
}

/** The traffic lines between the nodes on the map. */
export function trafficEdges(traffic: Traffic | undefined, nodes: readonly MapNode[]): TrafficEdge[] {
	if (traffic?.state !== "read") return [];
	const drawn = new Set([INTERNET, ...nodes.map((node) => node.id)]);
	return traffic.edges.filter(({ from, to }) => drawn.has(from) && drawn.has(to));
}
