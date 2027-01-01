import { formatDate, type TimePreferences } from "@/lib/time";

/** The length of the bullets a hidden secret key shows. */
export const SECRET_MASK = "x".repeat(24);

/** A date such as "Sep 2, 2026", or `today` for the current day. */
export function dayLabel(ms: number | undefined, nowMs: number, pref: TimePreferences, today = "Today"): string {
	if (ms === undefined || ms === 0) return "—";
	return new Date(ms).toDateString() === new Date(nowMs).toDateString() ? today : formatDate(ms, pref);
}
