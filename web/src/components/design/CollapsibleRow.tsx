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
	summary: ReactNode;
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
			<CollapsibleContent>
				<div className="flex flex-col gap-3 pt-3">{children}</div>
			</CollapsibleContent>
		</Collapsible>
	);
}
