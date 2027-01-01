import { useQuery } from "@connectrpc/connect-query";
import { listVolumeBackups } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

export const BACKUPS_REFRESH_MS = 60_000;

/** The backups of a volume in an environment, as its region last reported them. */
export function useVolumeBackups(resourceId: string, environmentId: string, enabled = true) {
	return useQuery(
		listVolumeBackups,
		{ resourceId, environmentId },
		{ enabled: enabled && environmentId !== "", refetchInterval: BACKUPS_REFRESH_MS },
	);
}
