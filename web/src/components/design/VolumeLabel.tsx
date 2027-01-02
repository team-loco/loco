import { Link } from "react-router";

import { cn } from "@/lib/utils";

import { VolumeTank } from "./VolumeTank";

/** A volume's icon and name, shown beside the name of the service or job that uses it; `to` links to the volume. */
export function VolumeLabel({ name, to, className }: { name: string; to?: string; className?: string }) {
	const classes = cn("inline-flex min-w-0 items-center gap-[5px] text-[11.5px] font-normal text-fg3", className);
	const face = (
		<>
			<VolumeTank className="w-[11px]" strokeWidth={2} />
			<span className="sr-only">Volume </span>
			<span className="truncate font-mono">{name}</span>
		</>
	);
	if (to === undefined)
		return (
			<span title="Volume attached" data-slot="volume-label" className={classes}>
				{face}
			</span>
		);
	return (
		<Link
			to={to}
			title="Volume attached"
			data-slot="volume-label"
			className={cn(classes, "relative z-1 hover:text-foreground")}
			onClick={(event) => {
				event.stopPropagation();
			}}
		>
			{face}
		</Link>
	);
}
