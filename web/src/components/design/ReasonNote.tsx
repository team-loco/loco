import { cn } from "@/lib/utils";

/** Why something failed, was canceled or waits; `failed` tints it as an error. */
export function ReasonNote({ reason, failed }: { reason: string; failed: boolean }) {
	return (
		<div
			className={cn(
				"shrink-0 rounded-md px-2.5 py-2 text-[12.5px] [overflow-wrap:anywhere] whitespace-pre-wrap",
				failed ? "bg-bad-bg text-bad-fg" : "bg-panel2 text-fg2",
			)}
		>
			{reason}
		</div>
	);
}
