import { cn } from "@/lib/utils";

import { VolumeTank } from "./VolumeTank";

/** A volume's icon and name, shown beside the name of the service or job that uses it. */
export function VolumeLabel({ name, className }: { name: string; className?: string }) {
	return (
		<span
			title="Volume attached"
			data-slot="volume-label"
			className={cn("inline-flex min-w-0 items-center gap-[5px] text-[11.5px] font-normal text-fg3", className)}
		>
			<VolumeTank className="w-[11px]" strokeWidth={2} />
			<span className="sr-only">Volume </span>
			<span className="truncate font-mono">{name}</span>
		</span>
	);
}
