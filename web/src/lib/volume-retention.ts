import { useVolumeRetentionMs } from "@/hooks/useVolumeRetention";
import { pluralize } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";

/** The time a deleted volume has left, in whole hours, rounded up. */
export function timeLeftLabel(leftMs: number): string {
	return leftMs < HOUR_MS ? "Less than an hour" : pluralize(Math.ceil(leftMs / HOUR_MS), "hour");
}

/** How long a deleted volume can still be restored, as a ring's share and in words; undefined for no delete. */
export function useRetentionLeft(deleteAfterMs: number | undefined, nowMs: number) {
	const retentionMs = useVolumeRetentionMs();
	if (deleteAfterMs === undefined) return undefined;
	const leftMs = Math.max(0, deleteAfterMs - nowMs);
	return {
		remaining: retentionMs === undefined ? undefined : leftMs / retentionMs,
		text: `${timeLeftLabel(leftMs)} left to restore`,
	};
}
