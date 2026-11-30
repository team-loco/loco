import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { queryCronActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { msToTimestamp } from "@/lib/time";

const POLL_MS = 10_000;
const MINUTE_MS = 60_000;

/** The runs, statistics, last run, next times and pause of cron jobs over the window that ends now. */
export function useCronActivity({
	environmentId,
	resourceIds,
	windowMs,
	bucketCount,
	nowMs,
}: {
	environmentId: string;
	resourceIds: readonly string[];
	windowMs: number;
	bucketCount: number;
	nowMs: number;
}) {
	const endMs = Math.ceil(nowMs / MINUTE_MS) * MINUTE_MS;
	const startMs = endMs - windowMs;
	const query = useQuery(
		queryCronActivity,
		{
			environmentId,
			resourceIds: [...resourceIds],
			region: "",
			startTime: msToTimestamp(startMs),
			endTime: msToTimestamp(endMs),
			bucketCount,
		},
		{
			enabled: environmentId !== "" && resourceIds.length > 0,
			placeholderData: keepPreviousData,
			refetchInterval: POLL_MS,
		},
	);
	return { query, startMs };
}
