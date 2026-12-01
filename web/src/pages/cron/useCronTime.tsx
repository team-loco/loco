import { createContext, use } from "react";

import type { TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";

/** The time zone the cron page shows every time in: the job's own. */
export const CronTimeZoneContext = createContext<string | undefined>(undefined);

/** The viewer's clock with the job's time zone. */
export function useCronTimePreferences(): TimePreferences {
	const { zone, clock } = useTimePreferences();
	return { zone, clock, timeZone: use(CronTimeZoneContext) };
}
