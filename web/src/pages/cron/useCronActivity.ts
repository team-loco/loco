import { useQuery } from "@connectrpc/connect-query";
import { useEffect, useRef } from "react";
import { queryCronActivity } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { msToTimestamp } from "@/lib/time";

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
	const identity = `${environmentId}/${windowMs}/${bucketCount}/${resourceIds.join(",")}`;
	const shownIdentityRef = useRef(identity);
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
			// A new minute moves the window; another job or range never borrows the old data.
			placeholderData: (previous) => (shownIdentityRef.current === identity ? previous : undefined),
			refetchInterval: ACTIVITY_POLL_MS,
		},
	);
	const loaded = query.data !== undefined && !query.isPlaceholderData;
	useEffect(() => {
		if (loaded) shownIdentityRef.current = identity;
	}, [loaded, identity]);
	return { query, startMs };
}
