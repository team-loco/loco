import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

import { pluralize } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";
import { durationToMs } from "@/pages/job/chart";

/** How long a deleted volume can be restored, in milliseconds; undefined until the API says. */
export function useVolumeRetentionMs(): number | undefined {
	const { data } = useQuery(getConfig, {});
	const ms = durationToMs(data?.volumeRetention);
	return ms === 0 ? undefined : ms;
}

/** How long a deleted volume can be restored, such as "48 hours"; undefined until the API says. */
export function useVolumeRetention(): string | undefined {
	const ms = useVolumeRetentionMs();
	return ms === undefined ? undefined : pluralize(Math.round(ms / HOUR_MS), "hour");
}
