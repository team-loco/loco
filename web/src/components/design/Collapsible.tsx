import type { ComponentProps } from "react";

import { CollapsibleContent as Content } from "@/components/ui/collapsible";
import { cn } from "@/lib/utils";

export { Collapsible, CollapsibleTrigger } from "@/components/ui/collapsible";

/** A collapsible's panel, which grows and fades open and shrinks and fades closed. */
export function CollapsibleContent({ className, ...props }: ComponentProps<typeof Content>) {
	return (
		<Content
			className={cn(
				"overflow-hidden [--radix-collapsible-content-height:var(--collapsible-panel-height)] motion-safe:transition-opacity motion-safe:duration-180 motion-safe:data-open:animate-collapsible-down motion-safe:data-closed:animate-collapsible-up motion-safe:data-starting-style:opacity-0 motion-safe:data-ending-style:opacity-0",
				className,
			)}
			{...props}
		/>
	);
}
