import type { ReactNode } from "react";

import { Button } from "./Button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./Tooltip";

function unsavedLabel(count: number | undefined): string {
	if (count === undefined) return "Unsaved changes";
	return `${count.toString()} unsaved ${count === 1 ? "change" : "changes"}`;
}

function SaveBar({
	count,
	names,
	saveLabel = "Save",
	children,
	onDiscard,
	onSave,
	saving,
	disabledReason,
	note,
}: {
	count?: number | undefined;
	names?: readonly string[] | undefined;
	saveLabel?: string | undefined;
	/** Controls left of Discard. */
	children?: ReactNode;
	onDiscard: () => void;
	onSave: () => void;
	saving: boolean;
	disabledReason: string | null;
	/** What saving does that the names don't say. */
	note?: string | undefined;
}) {
	const save = (
		<Button disabled={disabledReason !== null || saving} onClick={onSave}>
			{saving ? "Saving…" : saveLabel}
		</Button>
	);
	return (
		<div className="sticky bottom-4 z-20 flex animate-in items-center gap-3 savebar rounded-card bg-raise py-2.5 pr-2.5 pl-4 text-[13px] text-foreground shadow-bar duration-240 fade-in-0 slide-in-from-bottom-2 motion-reduce:animate-none">
			<span className="flex min-w-0 flex-1 flex-col">
				<span>{unsavedLabel(count)}</span>
				{names !== undefined && names.length > 0 && (
					<span className="text-[12px] break-words text-fg3">{names.join(", ")}</span>
				)}
				{note !== undefined && <span className="text-[12px] text-warn">{note}</span>}
			</span>
			{children}
			<Button variant="destructive-outline" size="sm" disabled={saving} onClick={onDiscard}>
				Discard
			</Button>
			{disabledReason === null ? (
				save
			) : (
				<Tooltip>
					<TooltipTrigger render={<span className="inline-flex" />}>{save}</TooltipTrigger>
					<TooltipContent>{disabledReason}</TooltipContent>
				</Tooltip>
			)}
		</div>
	);
}

export { SaveBar };
