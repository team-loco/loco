import { createContext, use } from "react";

import type { TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

/** The time zone the job page shows every time in: the job's own. */
export const JobTimeZoneContext = createContext<string | undefined>(undefined);

/** The viewer's clock with the job's time zone. */
export function useJobTimePreferences(): TimePreferences {
	const { zone, clock } = useTimePreferences();
	return { zone, clock, timeZone: use(JobTimeZoneContext) };
}
