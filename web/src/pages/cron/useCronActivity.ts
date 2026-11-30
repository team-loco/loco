import { useQuery } from "@connectrpc/connect-query";
import { queryCronActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { msToTimestamp } from "@/lib/time";

/** The request a connect-query key stands for, undefined when the key has none. */
function requestOf(key: readonly unknown[] | undefined): Map<string, unknown> | undefined {
	const entry = key?.[1];
	if (typeof entry !== "object" || entry === null || !("input" in entry)) return undefined;
	const { input } = entry;
	return typeof input === "object" && input !== null ? new Map(Object.entries(input)) : undefined;
}

const ACTIVITY_POLL_MS = 10_000;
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
			// A new minute moves the window; another job or bucket count never borrows the old data.
			placeholderData: (previous, previousQuery) => {
				const before = requestOf(previousQuery?.queryKey);
				const same =
					before?.get("environmentId") === environmentId &&
					before.get("bucketCount") === bucketCount &&
					JSON.stringify(before.get("resourceIds")) === JSON.stringify(resourceIds);
				return same ? previous : undefined;
			},
			refetchInterval: ACTIVITY_POLL_MS,
		},
	);
	return { query, startMs };
}
