import { useTransport } from "@connectrpc/connect-query";
import { useQuery } from "@tanstack/react-query";
import { listBuilds } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { LogOrder, type LogEntry } from "@gen/loco/observability/v1/observability_pb";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useNow } from "@/hooks/useNow";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { useTokenPage } from "@/hooks/useTokenPage";
import { followTail, type TailOptions } from "@/hooks/useTailLogs";
import { msToTimestamp } from "@/lib/time";

import type { BuildLogSource } from "./builds";

export const BUILD_LOG_LIMIT = 1000;
const REFRESH_MS = 15_000;

export interface BuildLog {
	entries: LogEntry[];
	truncated: boolean;
	isLoading: boolean;
	error: Error | null;
	refetch: () => Promise<unknown>;
}

interface TailedLog {
	entries: LogEntry[];
	cursor: string;
}

/**
 * Tails a running build's log into the query cache while a view shows it, up to BUILD_LOG_LIMIT
 * lines. The stream stops when the last view closes or the log is full, and resumes from the cached
 * cursor when a view opens again.
 */
function useBuildLogTail(filter: TailOptions, buildId: string, sinceMs: number | undefined) {
	const transport = useTransport();
	return useQuery({
		queryKey: ["build-log-tail", filter.workspaceId, buildId, sinceMs ?? null],
		enabled: sinceMs !== undefined,
		queryFn: async ({ client, queryKey, signal }) => {
			const cached = client.getQueryData<TailedLog>(queryKey) ?? { entries: [], cursor: "" };
			if (cached.entries.length >= BUILD_LOG_LIMIT) return cached;
			const full = new AbortController();
			const error = await followTail({
				transport,
				tail: { ...filter, sinceMs },
				cursor: cached.cursor,
				onBatch: (entries, cursor) => {
					const log = client.setQueryData<TailedLog>(queryKey, (previous = cached) => ({
						entries: [...previous.entries, ...entries].slice(0, BUILD_LOG_LIMIT),
						cursor,
					}));
					if (log !== undefined && log.entries.length >= BUILD_LOG_LIMIT) full.abort();
				},
				signal: AbortSignal.any([signal, full.signal]),
			});
			if (error !== null) throw error;
			return client.getQueryData<TailedLog>(queryKey) ?? cached;
		},
	});
}

/** A build's log lines in order: the last ones with `newest`, otherwise the first ones. */
export function useBuildLog(workspaceId: string, buildId: string, source: BuildLogSource, newest: boolean): BuildLog {
	const filter = {
		workspaceId,
		environmentId: "",
		allEnvironments: true,
		resourceIds: [],
		query: `build:${buildId}`,
	};
	const range = source.kind === "query" ? source : { startMs: 0, endMs: 0 };
	const nowMs = useNow(REFRESH_MS).getTime();
	// A finished build's lines can reach the log store after it finishes.
	const reachesNow = source.kind === "query" && source.endMs > nowMs;
	const query = useQueryLogs({
		...filter,
		...(reachesNow ? { refetchMs: REFRESH_MS } : {}),
		spanMs: range.endMs - range.startMs,
		limit: BUILD_LOG_LIMIT,
		order: newest ? LogOrder.NEWEST_FIRST : LogOrder.OLDEST_FIRST,
		startTime: msToTimestamp(range.startMs),
		endTime: msToTimestamp(range.endMs),
		enabled: source.kind === "query",
	});
	const tail = useBuildLogTail(filter, buildId, source.kind === "tail" ? source.sinceMs : undefined);
	const tailError = useHeldError(tail.error, retrying(tail));
	if (source.kind === "tail") {
		const entries = tail.data?.entries ?? [];
		return {
			entries,
			truncated: entries.length >= BUILD_LOG_LIMIT,
			isLoading: false,
			error: tailError,
			refetch: tail.refetch,
		};
	}
	return {
		entries: newest ? query.entries.toReversed() : query.entries,
		truncated: (newest ? query.olderCursor : query.newerCursor) !== "",
		isLoading: query.isLoading,
		error: query.error,
		refetch: query.refetch,
	};
}

/** One page of the resource's builds from originEnvironmentId: the page the last of tokens names. */
export function useResourceBuilds(
	resourceId: string,
	originEnvironmentId: string | undefined,
	pageSize: number,
	tokens: readonly string[],
) {
	const { query, error, nextPageToken, total } = useTokenPage(
		listBuilds,
		{ resourceId, originEnvironmentId: originEnvironmentId ?? "", pageSize },
		tokens,
		{
			enabled: resourceId !== "" && originEnvironmentId !== undefined && originEnvironmentId !== "",
			refetchInterval: REFRESH_MS,
		},
	);
	return {
		builds: query.data?.builds ?? [],
		nextPageToken,
		total,
		isLoading: query.isLoading,
		isFetching: query.isFetching,
		error,
		refetch: query.refetch,
		refresh: () => {
			void query.refetch();
		},
	};
}
