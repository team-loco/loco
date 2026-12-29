import { retrying, useHeldError } from "@/hooks/useHeldError";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Code, ConnectError, createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "@/lib/time";

import { observabilityMethod, observabilityService, scopedRequest, scopeReady } from "./observability-scope";

const NANOS_PER_SECOND = 1_000_000_000;

interface UseQueryLogsOptions {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	allEnvironments?: boolean;
	resourceIds: string[];
	spanMs: number;
	/** A log query; the API parses it. */
	query: string;
	cursor?: string;
	limit?: number;
	order?: LogOrder;
	startTime?: Timestamp;
	endTime?: Timestamp;
	around?: number | undefined;
	enabled?: boolean;
	keepPrevious?: boolean;
	/** Reloads the lines this often; a window without an end reaches the current time on each load. */
	refetchMs?: number;
}

export function logsQueryOptions(transport: Transport, options: UseQueryLogsOptions) {
	const {
		allEnvironments = false,
		spanMs,
		query,
		cursor = "",
		limit = 100,
		order = LogOrder.NEWEST_FIRST,
		startTime,
		endTime,
		around,
		enabled = true,
	} = options;
	const service = observabilityService(options);
	const params = { query, pageSize: limit, pageToken: cursor, order, startTime, endTime };
	return {
		queryKey: [
			...createConnectQueryKey({
				schema: observabilityMethod(options, "queryLogs"),
				transport,
				cardinality: "finite",
				input: scopedRequest(options, params),
			}),
			spanMs,
			around ?? null,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const now = Date.now();
			const client = createClient(service, transport);
			const request = {
				...params,
				startTime: startTime ?? msToTimestamp(now - spanMs),
				endTime: endTime ?? msToTimestamp(now),
			};
			const queryLogs = async (page: typeof request) =>
				await client.queryLogs(scopedRequest(options, page), { signal });
			if (around !== undefined) {
				const target = msToTimestamp(around);
				const before = {
					...target,
					seconds: target.nanos === 0 ? target.seconds - 1n : target.seconds,
					nanos: target.nanos === 0 ? NANOS_PER_SECOND - 1 : target.nanos - 1,
				};
				if (cursor === "") {
					const half = Math.max(1, Math.floor(limit / 2));
					const [older, newer] = await Promise.all([
						queryLogs({ ...request, endTime: before, pageSize: half, order: LogOrder.NEWEST_FIRST }),
						queryLogs({ ...request, startTime: target, pageSize: half, order: LogOrder.OLDEST_FIRST }),
					]);
					return {
						...older,
						entries: [...older.entries, ...newer.entries],
						olderCursor: older.nextPageToken,
						newerCursor: newer.nextPageToken,
					};
				}
				if (order === LogOrder.OLDEST_FIRST) request.startTime = target;
				else request.endTime = before;
			}
			const response = await queryLogs(request);
			return {
				...response,
				olderCursor: order === LogOrder.OLDEST_FIRST ? "" : response.nextPageToken,
				newerCursor: order === LogOrder.OLDEST_FIRST ? response.nextPageToken : "",
			};
		},
		enabled: enabled && scopeReady(options, allEnvironments),
		staleTime: 30_000,
	};
}

export function latestLogsQueryOptions(transport: Transport, options: UseQueryLogsOptions, end: number) {
	return {
		...logsQueryOptions(transport, {
			...options,
			cursor: "",
			order: LogOrder.NEWEST_FIRST,
			around: undefined,
			startTime: msToTimestamp(end - options.spanMs),
			endTime: msToTimestamp(end),
		}),
		staleTime: 0,
	};
}

/** Whether the server refused the request as written, such as a log query it can't parse. */
export function isRefused(error: unknown): boolean {
	return error instanceof ConnectError && error.code === Code.InvalidArgument;
}

export function useQueryLogs(options: UseQueryLogsOptions) {
	const transport = useTransport();
	const client = useQueryClient();
	const query = useQuery({
		...logsQueryOptions(transport, options),
		...(options.keepPrevious ? { placeholderData: keepPreviousData } : {}),
		...(options.refetchMs === undefined
			? {}
			: {
					// A query the server can't read stays unreadable.
					refetchInterval: (q: { state: { error: Error | null } }) =>
						isRefused(q.state.error) ? false : options.refetchMs!,
				}),
	});
	const error = useHeldError(query.error, retrying(query));
	return {
		entries: query.data?.entries ?? [],
		olderCursor: query.data?.olderCursor ?? "",
		newerCursor: query.data?.newerCursor ?? "",
		isLoading: query.isLoading && error === null,
		isPending: query.isPending && error === null,
		isPlaceholderData: query.isPlaceholderData,
		error,
		refetch: query.refetch,
		refetchLatest: () => {
			const end = Date.now();
			return { end, result: client.query(latestLogsQueryOptions(transport, options, end)) };
		},
	};
}
