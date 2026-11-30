import type { ReactNode } from "react";
import { ChevronDownIcon, ChevronRightIcon } from "lucide-react";

import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "./Collapsible";

export function CollapsibleRow({
	title,
	summary,
	open,
	onOpenChange,
	children,
}: {
	title: string;
	summary: string;
	open: boolean;
	onOpenChange: (open: boolean) => void;
	children: ReactNode;
}) {
	return (
		<Collapsible open={open} onOpenChange={onOpenChange} className="flex flex-col">
			<CollapsibleTrigger className="flex min-h-6 w-full items-center gap-2.5 rounded-sm text-left focus-visible:ring-2 focus-visible:ring-fg3 focus-visible:outline-none">
				<span className="text-[14px] font-medium">{title}</span>
				<span className="min-w-0 flex-1 truncate text-[12.5px] text-fg3">{summary}</span>
				{open ? <ChevronDownIcon className="size-3.5 text-fg3" /> : <ChevronRightIcon className="size-3.5 text-fg3" />}
			</CollapsibleTrigger>
			<CollapsibleContent className="overflow-hidden [--radix-collapsible-content-height:var(--collapsible-panel-height)] motion-safe:transition-opacity motion-safe:duration-180 motion-safe:data-open:animate-collapsible-down motion-safe:data-closed:animate-collapsible-up motion-safe:data-starting-style:opacity-0 motion-safe:data-ending-style:opacity-0">
				<div className="flex flex-col gap-3 pt-3">{children}</div>
			</CollapsibleContent>
		</Collapsible>
	);
}
