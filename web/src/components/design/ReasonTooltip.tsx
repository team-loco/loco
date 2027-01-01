import type { ReactElement } from "react";

import { Tooltip, TooltipContent, TooltipTrigger } from "./Tooltip";

/** Shows why something failed while `trigger` is hovered or focused; an empty reason shows nothing. */
export function ReasonTooltip({ reason, trigger }: { reason: string; trigger: ReactElement }) {
	const empty = reason === "";
	// Mounted without a reason too, so the trigger keeps its element and focus when a reason arrives or goes.
	return (
		<Tooltip disabled={empty}>
			<TooltipTrigger render={trigger} aria-description={empty ? undefined : reason} />
			<TooltipContent className="block max-h-[min(20rem,var(--available-height))] max-w-[min(28rem,var(--available-width))] overflow-y-auto overscroll-contain [overflow-wrap:anywhere] whitespace-pre-wrap">
				{reason}
			</TooltipContent>
		</Tooltip>
	);
}
