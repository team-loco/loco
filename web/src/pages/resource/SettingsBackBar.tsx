import { ArrowLeftIcon } from "lucide-react";

import { Button } from "@/components/design/Button";

/** Heads the settings of a bucket or volume with the way back. */
export function SettingsBackBar({
	name,
	envName,
	onBack,
}: {
	name: string;
	envName: string | undefined;
	onBack: () => void;
}) {
	return (
		<div className="flex items-center gap-3 border-b border-line pb-3.5">
			<Button variant="outline" size="sm" onClick={onBack}>
				<ArrowLeftIcon />
				Overview
			</Button>
			<span className="text-[13px] text-fg3">
				Settings for {name}
				{envName === undefined ? "" : ` in ${envName}`}
			</span>
		</div>
	);
}
