import { ResourceStatus, type EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

import { formatDate, type TimePreferences } from "@/lib/time";

/** The length of the bullets a hidden secret key shows. */
export const SECRET_MASK = "x".repeat(24);

export interface BucketNotice {
	message: string;
	detail: string;
}

/** What a failing region says while the bucket is degraded or unavailable; null when the bucket is not failing or says nothing. */
export function bucketNotice(environment: EnvironmentStatus | undefined): BucketNotice | null {
	if (environment?.status !== ResourceStatus.DEGRADED && environment?.status !== ResourceStatus.UNAVAILABLE)
		return null;
	const region = environment.regions.find((r) => (r.message ?? "") !== "" && r.status !== ResourceStatus.HEALTHY);
	if (region?.message === undefined) return null;
	return { message: region.message, detail: region.detail };
}

/** A date such as "Sep 2, 2026", or `today` for the current day. */
export function dayLabel(ms: number | undefined, nowMs: number, pref: TimePreferences, today = "Today"): string {
	if (ms === undefined || ms === 0) return "—";
	return new Date(ms).toDateString() === new Date(nowMs).toDateString() ? today : formatDate(ms, pref);
}
