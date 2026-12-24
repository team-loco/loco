import { useId } from "react";

import { Switch } from "@/components/design/Switch";
import { useAccountPreferences, useSaveAccountPreferences } from "@/lib/preferences";

import { SettingsCard, SettingsSection } from "./parts";

export function LogsSection() {
	const parsedJson = useAccountPreferences()?.logParsedJson === true;
	const save = useSaveAccountPreferences();
	const labelId = useId();
	const descriptionId = useId();
	return (
		<SettingsSection title="Logs">
			<SettingsCard className="flex items-center justify-between gap-4 px-5 py-[18px]">
				<span className="flex min-w-0 flex-col gap-0.5">
					<span id={labelId} className="text-[13px] font-medium">
						Parsed JSON
					</span>
					<span id={descriptionId} className="text-[12.5px] text-fg3">
						Show JSON objects and arrays inside log attributes as structured values.
					</span>
				</span>
				<Switch
					checked={parsedJson}
					onCheckedChange={(checked: boolean) => {
						save({ logParsedJson: checked });
					}}
					aria-labelledby={labelId}
					aria-describedby={descriptionId}
				/>
			</SettingsCard>
		</SettingsSection>
	);
}
