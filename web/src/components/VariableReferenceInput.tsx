import { ArrowRightIcon, BracesIcon, ChevronDownIcon } from "lucide-react";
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
	mode,
	onReference,
	className,
	onChange,
	onValue,
	...props
}: ComponentProps<typeof Input> & {
	onValue?: ((value: string) => void) | undefined;
	references: ReferenceOptions;
	mode: "key" | "value";
	onReference?: ((key: string, value: string) => void) | undefined;
}) {
	const [open, setOpen] = useState(false);
	const input = useRef<HTMLInputElement>(null);
	const selection = useRef({ start: 0, end: 0 });
	const editable = !props.readOnly && !props.disabled;
	const supportsPicker = mode === "value" || onReference !== undefined;
	const available = editable && supportsPicker;
	const rememberSelection = () => {
		const field = input.current;
		if (field) selection.current = { start: field.selectionStart ?? 0, end: field.selectionEnd ?? 0 };
	};
	const onPick = (item: PickItem) => {
		if (mode === "key") {
			onReference?.(item.key, item.ref);
		} else {
			const field = input.current;
			if (!field) return;
			const { start, end } = selection.current;
			const value = field.value.slice(0, start) + item.ref + field.value.slice(end);
			onValue?.(value);
			requestAnimationFrame(() => {
				field.focus();
				field.setSelectionRange(start + item.ref.length, start + item.ref.length);
			});
		}
	};
	return (
		<Popover open={open} onOpenChange={setOpen}>
			<div className="relative min-w-0">
				<Input
					{...props}
					ref={input}
					className={cn(className, available && "pr-9", available && mode === "key" && "pr-32")}
					onSelect={rememberSelection}
					onChange={(event) => {
						onChange?.(event);
						onValue?.(event.target.value);
						rememberSelection();
						const cursor = event.target.selectionStart ?? 0;
						const insertedDollar = event.nativeEvent instanceof InputEvent && event.nativeEvent.data === "$";
						const typedReference = mode === "value" && insertedDollar;
						if (available && typedReference) {
							selection.current = { start: cursor - 1, end: cursor };
							setOpen(true);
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
								aria-label={
									mode === "key" ? "Add reference" : `Insert reference into ${String(props["aria-label"] ?? "value")}`
								}
								onPointerDown={(event) => {
									event.preventDefault();
									rememberSelection();
								}}
							/>
						}
					>
						{mode === "key" ? (
							<>
								Add reference
								<ChevronDownIcon className="size-3" />
							</>
						) : (
							<BracesIcon className="size-3.5" />
						)}
					</PopoverTrigger>
				)}
			</div>
			<PopoverContent
				align="end"
				finalFocus={input}
				aria-label="Add a reference"
				className="flex max-h-[420px] w-[min(400px,calc(100vw-32px))] flex-col overflow-hidden p-0"
			>
				<Command>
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
											setOpen(false);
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
