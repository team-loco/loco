import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { ObservabilityService, LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "@/lib/time";

import { scopeReady } from "./observability-scope";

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
}

export function logsQueryOptions(
	transport: Transport,
	{
		workspaceId,
		installation = false,
		environmentId,
		allEnvironments = false,
		resourceIds,
		spanMs,
		query,
		cursor = "",
		limit = 100,
		order = LogOrder.NEWEST_FIRST,
		startTime,
		endTime,
		around,
		enabled = true,
	}: UseQueryLogsOptions,
) {
	const service = installation ? ObservabilityAdminService : ObservabilityService;
	const input = {
		...(installation ? {} : { workspaceId, environmentId: allEnvironments ? "" : environmentId, resourceIds }),
		query,
		pageSize: limit,
		pageToken: cursor,
		order,
		startTime,
		endTime,
	};
	return {
		queryKey: [
			...(installation
				? createConnectQueryKey({
						schema: ObservabilityAdminService.method.queryLogs,
						transport,
						cardinality: "finite",
						input,
					})
				: createConnectQueryKey({
						schema: ObservabilityService.method.queryLogs,
						transport,
						cardinality: "finite",
						input,
					})),
			spanMs,
			around ?? null,
		],
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const now = Date.now();
			const client = createClient(service, transport);
			const request = {
				...input,
				startTime: startTime ?? msToTimestamp(now - spanMs),
				endTime: endTime ?? msToTimestamp(now),
			};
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
						client.queryLogs({ ...request, endTime: before, pageSize: half, order: LogOrder.NEWEST_FIRST }, { signal }),
						client.queryLogs(
							{ ...request, startTime: target, pageSize: half, order: LogOrder.OLDEST_FIRST },
							{ signal },
						),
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
			const response = await client.queryLogs(request, { signal });
			return {
				...response,
				olderCursor: order === LogOrder.OLDEST_FIRST ? "" : response.nextPageToken,
				newerCursor: order === LogOrder.OLDEST_FIRST ? response.nextPageToken : "",
			};
		},
		enabled: enabled && scopeReady({ workspaceId, environmentId, installation }, allEnvironments),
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

export function useQueryLogs(options: UseQueryLogsOptions) {
	const transport = useTransport();
	const client = useQueryClient();
	const query = useQuery({
		...logsQueryOptions(transport, options),
		...(options.keepPrevious ? { placeholderData: keepPreviousData } : {}),
	});
	return {
		entries: query.data?.entries ?? [],
		olderCursor: query.data?.olderCursor ?? "",
		newerCursor: query.data?.newerCursor ?? "",
		isLoading: query.isLoading,
		isPlaceholderData: query.isPlaceholderData,
		error: query.error,
		refetch: query.refetch,
		refetchLatest: () => {
			const end = Date.now();
			return { end, result: client.query(latestLogsQueryOptions(transport, options, end)) };
		},
	};
}
