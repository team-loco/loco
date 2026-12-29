import type { ReactNode } from "react";

import { kindIcon } from "./icons";
import type { EntityNode } from "./model";

export function AccessRow({
	node,
	description,
	children,
}: {
	node: EntityNode;
	description: ReactNode;
	children: ReactNode;
}) {
	return (
		<div className="flex flex-wrap items-center gap-x-2.5 gap-y-2 border-b border-line py-2 pr-2.5 pl-3">
			<span className="flex shrink-0 text-fg3 [&_svg]:size-3.5">{kindIcon(node.kind)}</span>
			<span className="flex min-w-[9rem] flex-1 flex-col gap-px">
				<span className="font-mono text-[12.5px] [overflow-wrap:anywhere]">{node.label}</span>
				<span className="text-[11.5px] text-fg3 [overflow-wrap:anywhere]">{description}</span>
			</span>
			{children}
		</div>
	);
}
