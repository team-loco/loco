import type { ReactElement } from "react";

import { Tooltip, TooltipContent, TooltipTrigger } from "./Tooltip";

/** Shows why something failed while `trigger` is hovered or focused; without a reason, `trigger` is rendered as it is. */
export function ReasonTooltip({ reason, trigger }: { reason: string; trigger: ReactElement }) {
	if (reason === "") return trigger;
	return (
		<Tooltip>
			<TooltipTrigger render={trigger} aria-description={reason} />
			<TooltipContent className="[overflow-wrap:anywhere] whitespace-pre-line">{reason}</TooltipContent>
		</Tooltip>
	);
}
