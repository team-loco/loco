import { useQuery } from "@connectrpc/connect-query";
import type { ClusterStorage } from "@gen/loco/admin/v1/storage_pb";
import { listClusterStorage } from "@gen/loco/admin/v1/storage-StorageAdminService_connectquery";

import { useHeldRead } from "@/hooks/useHeldError";

export const STORAGE_POLL_MS = 30_000;
const NONE: ClusterStorage[] = [];

/** The storage totals of every cluster, refreshed every 30 seconds. */
export function useClusterStorage() {
	const query = useQuery(listClusterStorage, {}, { refetchInterval: STORAGE_POLL_MS });
	const error = useHeldRead(query);
	return {
		clusters: query.data?.clusters ?? NONE,
		metricsUnavailable: query.data?.objectStoreMetricsUnavailable ?? false,
		poolAlertPercent: query.data?.volumePoolAlertPercent ?? 0,
		storeAlertPercent: query.data?.objectStoreAlertPercent ?? 0,
		isLoading: query.isLoading && error === null,
		error,
		refetch: query.refetch,
	};
}
