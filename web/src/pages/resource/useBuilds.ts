import { useTransport } from "@connectrpc/connect-query";
import { useQuery } from "@tanstack/react-query";
import { listBuilds } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { LogOrder, type LogEntry } from "@gen/loco/observability/v1/observability_pb";

import { useQueryLogs } from "@/hooks/useQueryLogs";
import { useTokenPage } from "@/hooks/useTokenPage";
import { followTail, type TailOptions } from "@/hooks/useTailLogs";
import { msToTimestamp } from "@/lib/time";

import { appendTailBatch, type BuildLogSource, type TailedLog } from "./builds";

export const BUILD_LOG_LIMIT = 1000;
const REFRESH_MS = 15_000;

export interface BuildLog {
	entries: LogEntry[];
	truncated: boolean;
	isLoading: boolean;
	error: Error | null;
}

const NO_LOG: TailedLog = { entries: [], cursor: "" };

/**
 * Tails a running build's log into the query cache while a view shows it. The stream stops when the
 * last view closes and resumes from the cached cursor when one opens again.
 */
function useBuildLogTail(filter: TailOptions, buildId: string, sinceMs: number | undefined) {
	const transport = useTransport();
	return useQuery({
		queryKey: ["build-log-tail", filter.workspaceId, buildId, sinceMs ?? null],
		enabled: sinceMs !== undefined,
		queryFn: async ({ client, queryKey, signal }) => {
			const cached = () => client.getQueryData<TailedLog>(queryKey);
			const error = await followTail(
				transport,
				{ ...filter, sinceMs },
				() => cached()?.cursor ?? "",
				(entries, cursor) => {
					client.setQueryData<TailedLog>(queryKey, (log) => appendTailBatch(log, entries, cursor, BUILD_LOG_LIMIT));
				},
				signal,
			);
			if (error !== null) throw error;
			return cached() ?? NO_LOG;
		},
	});
}

export function useBuildLog(workspaceId: string, buildId: string, source: BuildLogSource): BuildLog {
	const filter = {
		workspaceId,
		environmentId: "",
		allEnvironments: true,
		resourceIds: [],
		query: `build:${buildId}`,
	};
	const range = source.kind === "query" ? source : { startMs: 0, endMs: 0 };
	const query = useQueryLogs({
		...filter,
		spanMs: range.endMs - range.startMs,
		limit: BUILD_LOG_LIMIT,
		order: LogOrder.OLDEST_FIRST,
		startTime: msToTimestamp(range.startMs),
		endTime: msToTimestamp(range.endMs),
		enabled: source.kind === "query",
	});
	const tail = useBuildLogTail(filter, buildId, source.kind === "tail" ? source.sinceMs : undefined);
	if (source.kind === "tail") {
		const entries = tail.data?.entries ?? [];
		return {
			entries,
			truncated: entries.length >= BUILD_LOG_LIMIT,
			isLoading: false,
			error: tail.error,
		};
	}
	return {
		entries: query.entries,
		truncated: query.newerCursor !== "",
		isLoading: query.isLoading,
		error: query.error,
	};
}

/** One page of the resource's builds from originEnvironmentId: the page the last of tokens names. */
export function useResourceBuilds(
	resourceId: string,
	originEnvironmentId: string | undefined,
	pageSize: number,
	tokens: readonly string[],
) {
	const { query, nextPageToken, total } = useTokenPage(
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
		error: query.error,
		refresh: () => {
			void query.refetch();
		},
	};
}
