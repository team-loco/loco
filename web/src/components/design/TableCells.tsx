import { CheckIcon, CopyIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Button } from "./Button";
import { useCopy } from "@/hooks/useCopy";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { formatFullTime, formatRelative } from "@/lib/time";

/** Text with a copy button that shows while the row is hovered or the button has focus. */
export function CopyCell({ children, copy, label }: { children: ReactNode; copy: string; label: string }) {
	const [copied, copyText] = useCopy();
	return (
		<span className="flex min-w-0 items-center gap-1">
			{children}
			<Button
				variant="ghost"
				size="icon-xs"
				aria-label={copied === null ? label : "Copied"}
				title={label}
				className="size-5 opacity-0 focus-visible:opacity-100 [tr:hover_&]:opacity-100"
				onClick={() => {
					copyText(copy, copy);
				}}
			>
				{copied === null ? <CopyIcon /> : <CheckIcon />}
			</Button>
		</span>
	);
}

/** How long ago `ms` was, with the full time on hover. */
export function TimeAgo({ ms, nowMs }: { ms: number | undefined; nowMs: number }) {
	const timePref = useTimePreferences();
	return (
		<span title={ms === undefined ? undefined : formatFullTime(ms, false, timePref)}>
			{ms === undefined ? "—" : formatRelative(ms, nowMs, { past: true })}
		</span>
	);
}

export const TIME_CELL = "font-mono text-[12px] text-fg2";
