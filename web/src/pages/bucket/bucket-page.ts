import {
	ProblemSeverity,
	ResourceStatus,
	type EnvironmentStatus,
	type RegionStatus,
} from "@gen/loco/resource/v1/resource_pb";

import type { NoticeTone } from "@/components/design/Notice";
import { formatDate, type TimePreferences } from "@/lib/time";

/** The length of the bullets a hidden secret key shows. */
export const SECRET_MASK = "x".repeat(24);

export interface BucketNotice {
	tone: NoticeTone;
	message: string;
	detail: string;
}

/**
 * What the bucket's regions say: a failing region's message while the bucket is degraded or
 * unavailable, else the first warning a region reports; null when the bucket has neither.
 */
export function bucketNotice(environment: EnvironmentStatus | undefined): BucketNotice | null {
	const failing = environment?.status === ResourceStatus.DEGRADED || environment?.status === ResourceStatus.UNAVAILABLE;
	const explains = (r: RegionStatus) =>
		(r.message ?? "") !== "" &&
		(failing ? r.status !== ResourceStatus.HEALTHY : r.problemSeverity === ProblemSeverity.WARNING);
	const region = environment?.regions.find(explains);
	if (region?.message === undefined) return null;
	return { tone: failing ? "bad" : "warn", message: region.message, detail: region.detail };
}

/** A date such as "Sep 2, 2026", or `today` for the current day. */
export function dayLabel(ms: number | undefined, nowMs: number, pref: TimePreferences, today = "Today"): string {
	if (ms === undefined || ms === 0) return "—";
	return new Date(ms).toDateString() === new Date(nowMs).toDateString() ? today : formatDate(ms, pref);
}
