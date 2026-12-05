import { queryLogBuckets as adminMethod } from "@gen/loco/admin/v1/observability-ObservabilityAdminService_connectquery";
import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { queryLogBuckets } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { LogBucketGroup } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "@/lib/time";

import { scopeReady } from "./observability-scope";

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
	const {
		start,
		end,
		enabled,
		allEnvironments,
		environmentId,
		groupBy = LogBucketGroup.LEVEL,
		installation,
		workspaceId,
		resourceIds,
		...filters
	} = options;
	return useQuery<
		typeof queryLogBuckets.input | typeof adminMethod.input,
		typeof queryLogBuckets.output | typeof adminMethod.output
	>(
		options.installation ? adminMethod : queryLogBuckets,
		{
			...filters,
			...(installation ? {} : { workspaceId, resourceIds, environmentId: allEnvironments ? "" : environmentId }),
			startTime: msToTimestamp(start),
			endTime: msToTimestamp(end),
			groupBy,
		},
		{
			enabled: enabled && scopeReady({ workspaceId, installation, environmentId }, allEnvironments),
			staleTime: Infinity,
			placeholderData: keepPreviousData,
		},
	);
}
