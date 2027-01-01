import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

import { pluralize } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";
import { durationToMs } from "@/pages/job/chart";

/** How long a deleted volume can be restored, such as "48 hours"; undefined until the API says. */
export function useVolumeRetention(): string | undefined {
	const { data } = useQuery(getConfig, {});
	const ms = durationToMs(data?.volumeRetention);
	if (ms === 0) return undefined;
	return pluralize(Math.round(ms / HOUR_MS), "hour");
}
