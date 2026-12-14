import { ArrowRight, Check, Copy } from "lucide-react";

import { useCopy } from "@/hooks/useCopy";
import { cn } from "@/lib/utils";

import { COPIED_MS, INSTALL_COMMAND } from "./links";

/** `closing` lays the pair out for the closing section: one 48px row that stacks below 640px. */
export function SplashCtas({
	onSignIn,
	redirecting,
	closing = false,
}: {
	onSignIn: () => void;
	redirecting: boolean;
	closing?: boolean;
}) {
	const [copied, copy] = useCopy(COPIED_MS);

	return (
		<div
			className={cn(
				"flex flex-wrap justify-center gap-2.5",
				closing && "mx-auto max-w-[600px] flex-col flex-nowrap gap-3 min-[641px]:flex-row",
			)}
		>
			<button
				type="button"
				title="Copy install command"
				onClick={() => {
					copy("install", INSTALL_COMMAND);
				}}
				className={cn(
					"inline-flex min-h-11 max-w-full items-center gap-3 rounded-lg border border-line2 bg-raise py-2 pr-2 pl-3.5 text-left font-mono text-[12.5px] min-[481px]:h-11 min-[481px]:py-0 min-[481px]:pl-4 min-[481px]:text-[13.5px]",
					closing && "min-h-12 min-w-0 flex-1 justify-between min-[641px]:h-12",
				)}
			>
				<span
					className={cn(
						"min-w-0 [overflow-wrap:anywhere]",
						closing && "min-[641px]:flex-1 min-[641px]:truncate min-[641px]:[overflow-wrap:normal]",
					)}
				>
					<span className="text-fg4">$</span> {INSTALL_COMMAND}
				</span>
				<span className="flex size-7 shrink-0 items-center justify-center rounded-md bg-panel text-fg2">
					{copied === null ? (
						<Copy aria-hidden="true" className="size-3.5" />
					) : (
						<Check aria-hidden="true" className="size-3.5" />
					)}
				</span>
			</button>
			<button
				type="button"
				onClick={onSignIn}
				disabled={redirecting}
				className={cn(
					"inline-flex h-11 items-center gap-2 rounded-lg bg-primary px-[18px] text-[15px] font-medium text-primary-foreground disabled:opacity-60",
					closing && "h-12 shrink-0 justify-center",
				)}
			>
				Get started
				<ArrowRight aria-hidden="true" className="size-[15px]" />
			</button>
		</div>
	);
}
