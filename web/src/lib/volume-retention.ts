import { useVolumeRetentionMs } from "@/hooks/useVolumeRetention";
import { pluralize } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";

/** How long a deleted volume can still be restored, as a ring's share and in words. */
export function useRetentionLeft(deleteAfterMs: number, nowMs: number) {
	const retentionMs = useVolumeRetentionMs();
	const leftMs = Math.max(0, deleteAfterMs - nowMs);
	return {
		remaining: retentionMs === undefined ? undefined : leftMs / retentionMs,
		text: `${pluralize(Math.ceil(leftMs / HOUR_MS), "hour")} left to restore`,
	};
}
