import { useState } from "react";
import { TimeZoneControl } from "@/components/design/TimeZoneControl";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useSaveAccountPreferences } from "@/lib/preferences";
import { formatFullTime } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { ClockFormat } from "@gen/loco/user/v1/preferences_pb";
import { SettingsCard, SettingsSection } from "./parts";

export function DateTimeSection() {
	const pref = useTimePreferences();
	const { clock } = pref;
	const save = useSaveAccountPreferences();
	const [now, setNow] = useState(Date.now);
	return (
		<SettingsSection title="Date and time">
			<SettingsCard className="flex flex-col gap-4 px-5 py-[18px]">
				<div className="flex flex-col gap-2">
					<span className="text-[13px] font-medium">Time zone</span>
					<TimeZoneControl
						onChange={() => {
							setNow(Date.now());
						}}
					/>
				</div>
				<div className="flex flex-col gap-2">
					<span className="text-[13px] font-medium">Clock</span>
					<ToggleGroup
						variant="segmented"
						aria-label="Clock"
						value={[clock]}
						onValueChange={(values) => {
							const next = values[0];
							if (next !== "24" && next !== "12") return;
							save({
								clockFormat: next === "12" ? ClockFormat.CLOCK_FORMAT_12_HOUR : ClockFormat.CLOCK_FORMAT_24_HOUR,
							});
							setNow(Date.now());
						}}
						className="self-start"
					>
						<ToggleGroupItem value="24">24-hour</ToggleGroupItem>
						<ToggleGroupItem value="12">12-hour</ToggleGroupItem>
					</ToggleGroup>
				</div>
				<div className="flex flex-col gap-2">
					<span className="text-[13px] font-medium">Shown as</span>
					<time className="font-mono text-[13px]" dateTime={new Date(now).toISOString()}>
						{formatFullTime(now, true, pref)}
					</time>
				</div>
			</SettingsCard>
		</SettingsSection>
	);
}
