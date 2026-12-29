import { useQuery } from "@connectrpc/connect-query";
import { listTelemetryFreshness } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { retrying, useHeldError } from "@/hooks/useHeldError";

export const POLL_MS = 60_000;

/** When Loco last stored telemetry from every cluster, or from the one cluster named. */
export function useTelemetryFreshness(clusterId = "") {
	const query = useQuery(listTelemetryFreshness, { clusterId }, { refetchInterval: POLL_MS });
	const error = useHeldError(query.error, retrying(query));
	return {
		data: query.data,
		error,
		isLoading: query.isLoading && error === null,
		refetch: query.refetch,
	};
}
