import { useQuery } from "@connectrpc/connect-query";
import { listVolumeBackups } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

export const BACKUPS_REFRESH_MS = 60_000;
const REQUESTED_REFRESH_MS = 5_000;

/** The backups of a volume in an environment, as its region last reported them. */
export function useVolumeBackups(resourceId: string, environmentId: string, enabled = true) {
	return useQuery(
		listVolumeBackups,
		{ resourceId, environmentId },
		{
			enabled: enabled && environmentId !== "",
			// A backup someone asked for shows up soon after it is made.
			refetchInterval: (query) =>
				query.state.data?.requestedAt === undefined ? BACKUPS_REFRESH_MS : REQUESTED_REFRESH_MS,
		},
	);
}
