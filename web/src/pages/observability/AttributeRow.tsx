import type { ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

const NUMERIC_RE = /^\d+(\.\d+)?$/;

/** The key, value and action columns every attribute row aligns to. */
export function AttributeGrid({ children }: { children: ReactNode }) {
	return <div className="grid grid-cols-[fit-content(45%)_minmax(0,1fr)_auto]">{children}</div>;
}

export function AttributeRow({ name, value, children }: { name: string; value: string; children: ReactNode }) {
	return (
		<div className="group/attr col-span-full grid grid-cols-subgrid items-start gap-2.5 border-b border-line py-1.5 last:border-b-0">
			<span className="font-mono text-[12.5px] [overflow-wrap:anywhere] text-fg3" title={name}>
				{name}
			</span>
			<span
				className={cn(
					"font-mono text-[12px] [overflow-wrap:anywhere]",
					NUMERIC_RE.test(value) ? "text-info-fg" : "text-foreground",
				)}
			>
				{value}
			</span>
			<span className="flex gap-px self-center opacity-40 group-focus-within/attr:opacity-100 group-hover/attr:opacity-100">
				{children}
			</span>
		</div>
	);
}

export function AttrAction({
	label,
	tip,
	disabled,
	onClick,
	children,
}: {
	label: string;
	tip: string;
	disabled: boolean;
	onClick: () => void;
	children: ReactNode;
}) {
	return (
		<Button
			variant="ghost"
			size="icon-xs"
			aria-label={label}
			title={tip}
			disabled={disabled}
			onClick={onClick}
			className="size-5 text-fg2 hover:text-foreground [&_svg]:size-3"
		>
			{children}
		</Button>
	);
}
