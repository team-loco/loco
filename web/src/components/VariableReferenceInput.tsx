import { ArrowRightIcon, BracesIcon, ChevronDownIcon, LinkIcon } from "lucide-react";
import { useRef, useState, type ComponentProps } from "react";
import { Link } from "react-router";
import { Button } from "@/components/design/Button";
import {
	Command,
	CommandEmpty,
	CommandGroup,
	CommandInput,
	CommandItem,
	CommandList,
} from "@/components/design/Command";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/design/Popover";
import { matchingGroups, shouldSuggest, valueQuery } from "@/lib/reference-suggest";
import { cn } from "@/lib/utils";

interface PickItem {
	name: string;
	value: string;
	key: string;
	ref: string;
}

export interface ReferenceOptions {
	groups: { title: string; items: PickItem[] }[];
	manageHref: string;
	environment: string;
}

// A value no option has: a plain word lists matches without highlighting one, so Enter keeps what was typed.
const NONE = "\u0000";
const NAME_MIN_LETTERS = 1;
const VALUE_MIN_LETTERS = 2;

export function VariableReferenceInput({
	references: { groups, manageHref, environment },
	onReference,
	className,
	onValue,
	...props
}: Omit<ComponentProps<typeof Input>, "onChange"> & {
	onValue: (value: string) => void;
	references: ReferenceOptions;
	onReference?: ((key: string, value: string) => void) | undefined;
}) {
	const [picker, setPicker] = useState<"typing" | "search" | null>(null);
	const [query, setQuery] = useState("");
	const [active, setActive] = useState("");
	const keyMode = onReference !== undefined;
	const commandRef = useRef<HTMLDivElement>(null);
	const inputRef = useRef<HTMLInputElement>(null);
	const selectionRef = useRef({ start: 0, end: 0 });
	const available = !props.readOnly && !props.disabled;
	const rememberSelection = () => {
		const field = inputRef.current;
		if (field) selectionRef.current = { start: field.selectionStart ?? 0, end: field.selectionEnd ?? 0 };
	};
	const onPick = (item: PickItem) => {
		if (onReference) {
			onReference(item.key, item.ref);
		} else {
			const field = inputRef.current;
			if (!field) return;
			const { start, end } = selectionRef.current;
			const value = field.value.slice(0, start) + item.ref + field.value.slice(end);
			onValue(value);
			requestAnimationFrame(() => {
				field.focus();
				field.setSelectionRange(start + item.ref.length, start + item.ref.length);
			});
		}
	};
	const typing = picker === "typing";
	const shown = typing ? matchingGroups(groups, query) : groups;
	return (
		<Popover
			open={picker !== null}
			onOpenChange={(open) => {
				setPicker(open ? "search" : null);
			}}
		>
			<div className="@container relative min-w-0">
				<Input
					{...props}
					ref={inputRef}
					className={cn(className, available && (keyMode ? "pr-9 @[14rem]:pr-32" : "pr-9"))}
					onSelect={() => {
						if (picker !== "typing") rememberSelection();
					}}
					onKeyDown={(event) => {
						if (picker !== "typing") return;
						if (event.key === "Enter" && active === NONE) {
							setPicker(null);
						} else if (event.key === "Escape") {
							event.preventDefault();
							event.stopPropagation();
							setPicker(null);
						} else if (["ArrowDown", "ArrowUp", "Enter"].includes(event.key)) {
							event.preventDefault();
							commandRef.current?.dispatchEvent(new KeyboardEvent("keydown", { key: event.key, bubbles: true }));
						}
					}}
					onChange={(event) => {
						onValue(event.target.value);
						rememberSelection();
						const cursor = event.target.selectionStart ?? 0;
						const typed = keyMode
							? { start: 0, query: event.target.value, explicit: false }
							: valueQuery(event.target.value, cursor);
						if (available && shouldSuggest(typed, groups, keyMode ? NAME_MIN_LETTERS : VALUE_MIN_LETTERS)) {
							if (!keyMode) selectionRef.current = { start: typed.start, end: cursor };
							setQuery(typed.query);
							setActive(typed.explicit ? "" : NONE);
							setPicker("typing");
						} else {
							setPicker(null);
						}
					}}
				/>
				{available && (
					<PopoverTrigger
						render={
							<Button
								type="button"
								variant="ghost"
								size="sm"
								className="absolute top-1/2 right-1 h-6 -translate-y-1/2 gap-1 px-1.5 font-sans text-[11.5px]"
								aria-label={keyMode ? "Add reference" : `Insert reference into ${props["aria-label"] ?? "value"}`}
								onPointerDown={(event) => {
									event.preventDefault();
									rememberSelection();
								}}
							/>
						}
					>
						{keyMode ? (
							<>
								<LinkIcon className="size-3.5 @[14rem]:hidden" />
								<span className="hidden @[14rem]:inline">Add reference</span>
								<ChevronDownIcon className="hidden size-3 @[14rem]:block" />
							</>
						) : (
							<BracesIcon className="size-3.5" />
						)}
					</PopoverTrigger>
				)}
			</div>
			<PopoverContent
				align="end"
				finalFocus={() => {
					const field = inputRef.current;
					return field?.ownerDocument.activeElement === field?.ownerDocument.body ? field : false;
				}}
				initialFocus={picker === "typing" ? false : undefined}
				aria-label="Add a reference"
				className="flex max-h-[420px] w-[min(400px,calc(100vw-32px))] flex-col overflow-hidden p-0"
			>
				{/* Remounting per query highlights the first match of a started reference again. */}
				<Command
					ref={commandRef}
					key={typing ? query : "search"}
					shouldFilter={!typing}
					{...(typing && { value: active, onValueChange: setActive })}
				>
					{!typing && (
						<CommandInput
							compact
							placeholder="Search secrets and resources"
							aria-label="Search secrets and resources"
						/>
					)}
					<CommandList className="p-1.5">
						<CommandEmpty>No matches found.</CommandEmpty>
						{shown.map((group) => (
							<CommandGroup key={group.title} heading={group.title}>
								{group.items.map((item) => (
									<CommandItem
										key={item.ref}
										value={item.name}
										className="h-8 gap-4 px-2.5 text-[12.5px] [&>svg:last-child]:hidden"
										onSelect={() => {
											onPick(item);
											setPicker(null);
										}}
									>
										<span className="max-w-[65%] shrink-0 truncate font-mono">{item.name}</span>
										<span className="ml-auto min-w-0 truncate text-right font-mono text-[11.5px] text-fg3">
											{item.value}
										</span>
									</CommandItem>
								))}
							</CommandGroup>
						))}
					</CommandList>
				</Command>
				<Link
					to={manageHref}
					className="flex items-center gap-1 border-t border-line px-3.5 py-[9px] text-[12.5px] text-fg2 no-underline hover:text-foreground"
				>
					Manage secrets in <InlineCode>{environment}</InlineCode>
					<ArrowRightIcon className="ml-auto size-3.5" />
				</Link>
			</PopoverContent>
		</Popover>
	);
}
