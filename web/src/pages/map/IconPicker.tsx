import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";

import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { cn } from "@/lib/utils";

import { SERVICE_ICONS } from "./icons";

/** Picks the icon a service has on the map. */
export function IconPicker({ value, onPick }: { value: ServiceMapIcon; onPick: (icon: ServiceMapIcon) => void }) {
	return (
		<div className="flex flex-col gap-1.5 border-t border-line pt-2">
			<span className="text-[12px] text-fg3">Icon</span>
			<ToggleGroup
				aria-label="Icon"
				className="grid w-full grid-cols-4 gap-1"
				value={[String(value)]}
				onValueChange={(next: string[]) => {
					const picked = SERVICE_ICONS.find(({ icon }) => String(icon) === next[0]);
					if (picked !== undefined) onPick(picked.icon);
				}}
			>
				{SERVICE_ICONS.map(({ icon, label, Icon, color }) => (
					<ToggleGroupItem
						key={label}
						value={String(icon)}
						className="h-12 min-w-0 flex-col gap-1 px-0 text-[11.5px] font-normal text-fg2 aria-pressed:text-foreground"
					>
						<Icon className={cn("size-4", color)} />
						{label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
		</div>
	);
}
