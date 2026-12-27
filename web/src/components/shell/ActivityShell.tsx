import "./Activity.css";
import { parseAsStringLiteral, useQueryState } from "nuqs";
import { XIcon } from "lucide-react";
import type { ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { Skeleton } from "@/components/design/Skeleton";
import { Kbd } from "@/components/design/Kbd";
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from "@/components/design/Sheet";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import type { ActivityLevel } from "@/lib/activity-deploys";
import { formatTotal } from "@/lib/paging";
import { formatRelative } from "@/lib/time";
import { severityStyle, type Severity } from "@/pages/observability/events";

const LEVEL_PARSER = parseAsStringLiteral(["all", "warn"] as const satisfies readonly ActivityLevel[]).withDefault(
	"all",
);
const PULSE = "M2 12h4l3-8 6 16 3-8h4";
const SEVERITY_LABEL = { error: "Error", warning: "Warning", normal: "Info" } as const;

/** The drawer's level filter, kept in the address bar. */
export function useActivityLevel() {
	return useQueryState("activity-level", LEVEL_PARSER);
}

export function ActivityCard({ children }: { children: ReactNode }) {
	return (
		<li className="dwa flex flex-col gap-2 rounded-[10px] bg-panel px-4 py-3.5 shadow-[inset_0_0_0_1px_var(--line)]">
			{children}
		</li>
	);
}

/** A card's first line: the event's severity and how long ago it happened. */
export function EventHeader({
	type,
	severity,
	ts,
	nowMs,
}: {
	type: string;
	severity: Severity;
	ts: number;
	nowMs: number;
}) {
	return (
		<div className="flex items-center justify-between gap-2.5">
			<span className="inline-flex items-center gap-2 text-[13px]">
				<StatusGlyph glyph={type.endsWith(".recovered") ? "ok" : severityStyle(severity).glyph} />
				{SEVERITY_LABEL[severity]}
			</span>
			<span className="font-mono text-[12px] text-fg3">{formatRelative(ts, nowMs, { past: true })}</span>
		</div>
	);
}

/** The top bar's Activity button; a `count` is announced, and shows beside the label when it is above zero. */
export function ActivityButton({
	label,
	count,
	open,
	onOpen,
}: {
	label: string;
	count?: number | undefined;
	open: boolean;
	onOpen: () => void;
}) {
	return (
		<Button
			variant="outline"
			aria-label={count !== undefined ? `${label}, ${formatTotal(count)} active` : label}
			aria-haspopup="dialog"
			aria-expanded={open}
			onClick={onOpen}
			className="act-btn gap-[7px] border-line bg-background pr-2.5 pl-[9px] text-fg2 hover:border-line2 hover:bg-background hover:text-foreground aria-expanded:border-line2 aria-expanded:bg-background aria-expanded:text-foreground dark:border-line dark:bg-background dark:hover:border-line2 dark:hover:bg-background dark:aria-expanded:bg-background"
		>
			<span className="act-ico" aria-hidden>
				<svg
					viewBox="0 0 24 24"
					width="15"
					height="15"
					fill="none"
					stroke="currentColor"
					strokeWidth="2"
					strokeLinecap="round"
					strokeLinejoin="round"
				>
					<path className="act-base" d={PULSE} />
					<path className="act-pulse" pathLength="100" d={PULSE} />
				</svg>
			</span>
			<span className="hidden md:inline">{label}</span>
			{count !== undefined && count > 0 && <span className="act-n font-mono">{formatTotal(count)}</span>}
		</Button>
	);
}

/** A list item with a ghost button that loads more cards. */
export function ShowMore({
	children,
	disabled = false,
	onClick,
}: {
	children: ReactNode;
	disabled?: boolean;
	onClick: () => void;
}) {
	return (
		<li className="flex justify-center">
			<Button variant="ghost" disabled={disabled} onClick={onClick}>
				{children}
			</Button>
		</li>
	);
}

/** The drawer: a title, a level filter, which it keeps in the address bar and clears on close, beside `filter`, and `children` as the cards of its list. */
export function ActivityPanel({
	open,
	onOpenChange,
	title,
	closeLabel,
	filter,
	loading = false,
	children,
}: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	title: ReactNode;
	closeLabel: string;
	filter?: ReactNode;
	/** Whether more may come, so an empty list is not yet known to be empty. */
	loading?: boolean;
	children: ReactNode;
}) {
	const [level, setLevel] = useActivityLevel();
	const change = (next: boolean) => {
		if (!next) void setLevel(null);
		onOpenChange(next);
	};
	return (
		<Sheet open={open} onOpenChange={change}>
			<SheetContent showCloseButton={false}>
				<SheetHeader>
					<SheetTitle className="text-[26px] leading-[1.15] tracking-[-0.03em]">{title}</SheetTitle>
					<Tooltip>
						<TooltipTrigger
							render={
								<Button
									variant="ghost"
									size="icon-sm"
									aria-label={closeLabel}
									onClick={() => {
										change(false);
									}}
									className="absolute top-[18px] right-4"
								/>
							}
						>
							<XIcon />
						</TooltipTrigger>
						<TooltipContent className="flex items-center gap-2">
							Close
							<Kbd>esc</Kbd>
						</TooltipContent>
					</Tooltip>
				</SheetHeader>
				<div className="flex shrink-0 items-center gap-2 px-4 pt-3">
					<ToggleGroup
						variant="segmented"
						aria-label="Level"
						value={[level]}
						onValueChange={(v: string[]) => {
							void setLevel(v[0] === "warn" ? "warn" : "all", { history: "replace" });
						}}
					>
						<ToggleGroupItem value="all">All</ToggleGroupItem>
						<ToggleGroupItem value="warn">Warnings</ToggleGroupItem>
					</ToggleGroup>
					{filter}
				</div>
				<SheetBody className="p-4">
					<ul className="flex flex-col gap-2.5">
						{children}
						{loading ? (
							<li role="status" aria-label="Loading activity" className="hidden only:block">
								<Skeleton className="h-28" />
							</li>
						) : (
							<li className="hidden px-2 py-12 text-center text-[13.5px] text-fg3 only:block">
								{level === "warn" ? "No warnings." : "Nothing here yet."}
							</li>
						)}
					</ul>
				</SheetBody>
			</SheetContent>
		</Sheet>
	);
}
