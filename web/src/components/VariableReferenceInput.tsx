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
						if (event.key === "Escape") {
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
						const insertedDollar = event.nativeEvent instanceof InputEvent && event.nativeEvent.data === "$";
						const typedReference = !keyMode && insertedDollar;
						if (available && typedReference) {
							selectionRef.current = { start: cursor - 1, end: cursor };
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
				<Command ref={commandRef}>
					<CommandInput compact placeholder="Search secrets and resources" aria-label="Search secrets and resources" />
					<CommandList className="p-1.5">
						<CommandEmpty>No matches found.</CommandEmpty>
						{groups.map((group) => (
							<CommandGroup key={group.title} heading={group.title}>
								{group.items.map((item) => (
									<CommandItem
										key={item.ref}
										value={item.name}
										className="h-7.5 justify-between gap-3 text-[12.5px]"
										onSelect={() => {
											onPick(item);
											setPicker(null);
										}}
									>
										<span className="font-mono">{item.name}</span>
										<span className="min-w-0 truncate font-mono text-[11.5px] text-fg3">{item.value}</span>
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
