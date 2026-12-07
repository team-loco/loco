import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { LogBucketGroup } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "@/lib/time";

import { observabilityMethod, scopedRequest, scopeReady } from "./observability-scope";

export function useLogBuckets(options: {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	allEnvironments: boolean;
	resourceIds: string[];
	query: string;
	start: number;
	end: number;
	intervalSeconds: number;
	groupBy?: LogBucketGroup;
	enabled: boolean;
}) {
	const { start, end, enabled, allEnvironments, groupBy = LogBucketGroup.LEVEL, query, intervalSeconds } = options;
	return useQuery(
		observabilityMethod(options, "queryLogBuckets"),
		scopedRequest(options, {
			query,
			intervalSeconds,
			startTime: msToTimestamp(start),
			endTime: msToTimestamp(end),
			groupBy,
		}),
		{
			enabled: enabled && scopeReady(options, allEnvironments),
			staleTime: Infinity,
			placeholderData: keepPreviousData,
		},
	);
}
