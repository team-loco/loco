import type { RuntimeEvent as Event } from "@/lib/runtime-events";
import { maybeTsMs, tsMs } from "@/lib/time";

export const WARNING_WINDOW_MS = 3_600_000;

const WARNING = "resource.degraded";

export function isWarning(event: Event): boolean {
	return event.type === WARNING;
}

export function newestFirst(events: Event[]): Event[] {
	return events.toSorted((a, b) => tsMs(b.timestamp) - tsMs(a.timestamp));
}

export function recentWarningCount(events: Event[], nowMs: number): number {
	return events.filter((e) => {
		const ms = maybeTsMs(e.timestamp);
		return isWarning(e) && ms !== undefined && ms <= nowMs && nowMs - ms <= WARNING_WINDOW_MS;
	}).length;
}
