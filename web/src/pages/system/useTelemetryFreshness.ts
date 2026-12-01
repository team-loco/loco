import { useQuery } from "@connectrpc/connect-query";
import { listTelemetryFreshness } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";

export const POLL_MS = 60_000;

/** When Loco last stored telemetry from every cluster, or from the one cluster named. */
export function useTelemetryFreshness(clusterId = "") {
	return useQuery(listTelemetryFreshness, { clusterId }, { refetchInterval: POLL_MS });
}
