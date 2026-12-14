import { ResourceStatus, type EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

import { regionEndpoint } from "@/lib/bucket";
import { formatDate, type TimePreferences } from "@/lib/time";

/** The length of the bullets a hidden secret key shows. */
export const SECRET_MASK = "x".repeat(24);

/** The region's S3 endpoint a client connects to: the bucket's S3_ENDPOINT output, else its address without the bucket's name. */
export function s3Endpoint(outputs: readonly { key: string; value: string }[], domain: string | null): string | null {
	const output = outputs.find((o) => o.key === "S3_ENDPOINT")?.value ?? "";
	return output === "" ? regionEndpoint(domain) : output;
}

/** The message of the first region that is degraded or unavailable; null when the bucket is not failing or says nothing. */
export function failureMessage(environment: EnvironmentStatus | undefined): string | null {
	if (environment?.status !== ResourceStatus.DEGRADED && environment?.status !== ResourceStatus.UNAVAILABLE)
		return null;
	const failing = environment.regions.find((r) => (r.message ?? "") !== "");
	return failing?.message ?? null;
}

/** A date such as "Sep 2, 2026", or `today` for the current day. */
export function dayLabel(ms: number | undefined, nowMs: number, pref: TimePreferences, today = "Today"): string {
	if (ms === undefined || ms === 0) return "—";
	return new Date(ms).toDateString() === new Date(nowMs).toDateString() ? today : formatDate(ms, pref);
}
