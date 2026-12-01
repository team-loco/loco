import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { useQuery } from "@connectrpc/connect-query";
import { listTelemetryFreshness } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import type { ClusterFreshness } from "@gen/loco/cluster/v1/cluster_pb";

import { useNow } from "@/hooks/useNow";

const POLL_MS = 60_000;
/** The range the cluster list reads collectors over; it shows only each cluster's newest telemetry. */
const RECENT_MS = 60 * 60_000;

/** When Loco last stored telemetry from each cluster, and from each collector that sent its own metrics from `from` to `to`. */
export function useTelemetryFreshness(range?: { from: number; to: number }) {
	const now = useNow(POLL_MS).getTime();
	const to = range?.to ?? now;
	const from = range?.from ?? to - RECENT_MS;
	const query = useQuery(
		listTelemetryFreshness,
		{ startTime: timestampFromMs(from), endTime: timestampFromMs(to) },
		{ refetchInterval: POLL_MS, placeholderData: (previous) => previous },
	);
	// Undefined until the API answers, and when it keeps no telemetry.
	const byCluster =
		query.data === undefined
			? undefined
			: new Map<string, ClusterFreshness>(query.data.clusters.map((c) => [c.clusterId, c]));
	return { byCluster, query };
}
