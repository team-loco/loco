import { ClockFormat, TimeDisplay } from "@gen/loco/user/v1/preferences_pb";

import { useAccountPreferences } from "./preferences";

export function useTimePreferences() {
	const account = useAccountPreferences();
	return {
		zone: account?.timeDisplay === TimeDisplay.UTC ? "utc" : "local",
		clock: account?.clockFormat === ClockFormat.CLOCK_FORMAT_12_HOUR ? "12" : "24",
	} as const;
}
