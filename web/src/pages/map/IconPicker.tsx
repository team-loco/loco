import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";

import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";

import { SERVICE_ICONS } from "./icons";

/** Picks what a service is shown as on the map. */
export function IconPicker({ value, onPick }: { value: ServiceMapIcon; onPick: (icon: ServiceMapIcon) => void }) {
	return (
		<div className="flex flex-col gap-1.5 border-t border-line pt-2">
			<span className="text-[12px] text-fg3">Shown as</span>
			<ToggleGroup
				aria-label="Shown as"
				className="grid w-full grid-cols-4 gap-1"
				value={[String(value)]}
				onValueChange={(next: string[]) => {
					const picked = SERVICE_ICONS.find(({ icon }) => String(icon) === next[0]);
					if (picked !== undefined) onPick(picked.icon);
				}}
			>
				{SERVICE_ICONS.map(({ icon, label, Icon }) => (
					<ToggleGroupItem
						key={label}
						value={String(icon)}
						className="h-12 min-w-0 flex-col gap-1 px-0 text-[11.5px] font-normal text-fg2 aria-pressed:text-foreground"
					>
						<Icon className="size-4" />
						{label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
		</div>
	);
}
