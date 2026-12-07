import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { msToTimestamp } from "@/lib/time";
import { observabilityMethod, scopedRequest, scopeReady } from "./observability-scope";
import type { TraceScopeOptions } from "./useGetTrace";

interface TraceBucketsOptions extends TraceScopeOptions {
	start: number;
	end: number;
	query: string;
	intervalSeconds: number;
}

export function useTraceBuckets(options: TraceBucketsOptions) {
	const { enabled = true, start, end, query, intervalSeconds } = options;
	return useQuery(
		observabilityMethod(options, "queryTraceBuckets"),
		scopedRequest(options, {
			query,
			intervalSeconds,
			startTime: msToTimestamp(start),
			endTime: msToTimestamp(end),
		}),
		{ enabled: enabled && scopeReady(options), staleTime: Infinity, placeholderData: keepPreviousData },
	);
}
