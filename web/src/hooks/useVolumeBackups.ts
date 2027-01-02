import { useQuery } from "@connectrpc/connect-query";
import { listVolumeBackups } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

export const BACKUPS_REFRESH_MS = 60_000;
export const REQUESTED_REFRESH_MS = 5_000;

/** The backups of a volume in an environment, as its region last reported them; `followRequest` reads a requested one often. */
export function useVolumeBackups(resourceId: string, environmentId: string, enabled = true, followRequest = false) {
	return useQuery(
		listVolumeBackups,
		{ resourceId, environmentId },
		{
			enabled: enabled && environmentId !== "",
			refetchInterval: (query) => {
				const waiting = query.state.data?.enabled === true && query.state.data.requestedAt !== undefined;
				return followRequest && waiting ? REQUESTED_REFRESH_MS : BACKUPS_REFRESH_MS;
			},
		},
	);
}
