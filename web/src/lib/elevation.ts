import { ConnectError } from "@connectrpc/connect";
import { ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import type { SystemElevation } from "@gen/loco/admin/v1/admin_pb";

import { tsMs } from "@/lib/time";

/** The lengths an operator picks for an elevation; the API defaults to an hour and allows up to eight. */
export const ELEVATION_DURATIONS = [
	{ value: "900", label: "15 min" },
	{ value: "3600", label: "1 hour" },
	{ value: "14400", label: "4 hours" },
	{ value: "28800", label: "8 hours" },
] as const;

export const DEFAULT_ELEVATION_SECONDS = "3600";

/** Milliseconds left in the elevation at `now`, or 0 once it has ended or when there is none. */
export function elevationRemainingMs(elevation: SystemElevation | undefined, now: number): number {
	if (elevation?.endsAt === undefined) return 0;
	return Math.max(0, tsMs(elevation.endsAt) - now);
}

/** Whether the API refused `error`'s request until the caller elevates their installation role. */
export function elevationRequired(error: unknown): boolean {
	return (
		error instanceof ConnectError &&
		error.findDetails(ErrorInfoSchema).some((d) => d.domain === "loco.admin" && d.reason === "ELEVATION_REQUIRED")
	);
}
