import { CheckIcon, ChevronsUpDownIcon } from "lucide-react";
import { use, useState, type ReactNode } from "react";

import { Button } from "./Button";
import { Command, CommandEmpty, CommandInput, CommandItem, CommandList } from "./Command";
import { FieldControlContext } from "./Field";
import { Popover, PopoverContent, PopoverTrigger } from "./Popover";
import { cn } from "@/lib/utils";

/** A single choice from a list, with a search box in the open list; sits inside a `Field`. */
export function SearchSelect({
	options,
	value,
	placeholder,
	searchPlaceholder,
	empty = "Nothing matches.",
	disabled = false,
	mono = false,
	footer,
	custom,
	onChange,
}: {
	options: readonly { value: string; label: string; detail?: string }[];
	value: string;
	placeholder: string;
	searchPlaceholder: string;
	empty?: string;
	disabled?: boolean;
	mono?: boolean;
	footer?: ReactNode;
	/** Offers the typed text as a choice when it is acceptable, for a value outside the list. */
	custom?: { accepts: (text: string) => boolean; label: (text: string) => string; onPick: (text: string) => void };
	onChange: (value: string) => void;
}) {
	const [open, setOpen] = useState(false);
	const [text, setText] = useState("");
	const typed = text.trim();
	const field = use(FieldControlContext);
	const selected = options.find((o) => o.value === value);
	return (
		<Popover
			open={open}
			onOpenChange={(next) => {
				setOpen(next);
				setText("");
			}}
		>
			<PopoverTrigger
				disabled={disabled}
				render={
					<Button
						type="button"
						aria-labelledby={field?.labelId}
						variant="outline"
						aria-invalid={field?.invalid === true ? true : undefined}
						aria-describedby={field?.describedBy}
						className="h-9 w-full justify-between px-3 text-[13px]"
					/>
				}
			>
				<span className={cn("truncate", mono && "font-mono", value === "" && "text-fg3")}>
					{selected?.label ?? (value === "" ? placeholder : value)}
				</span>
				<ChevronsUpDownIcon className="text-fg3" />
			</PopoverTrigger>
			<PopoverContent align="start" className="w-(--anchor-width) min-w-[260px] p-0">
				<Command>
					<CommandInput
						compact
						placeholder={searchPlaceholder}
						aria-label={searchPlaceholder}
						value={text}
						onValueChange={setText}
					/>
					<CommandList className="max-h-[280px] p-[5px]">
						<CommandEmpty>{custom?.accepts(typed) === true ? "" : empty}</CommandEmpty>
						{custom?.accepts(typed) === true && (
							<CommandItem
								value={`${typed} use typed`}
								onSelect={() => {
									custom.onPick(typed);
									setOpen(false);
									setText("");
								}}
							>
								<span className="min-w-0 flex-1 truncate">{custom.label(typed)}</span>
							</CommandItem>
						)}
						{options.map((option) => (
							<CommandItem
								key={option.value}
								value={`${option.label} ${option.detail ?? ""}`}
								onSelect={() => {
									onChange(option.value);
									setOpen(false);
								}}
							>
								<span className={cn("min-w-0 flex-1 truncate", mono && "font-mono text-[12.5px]")}>{option.label}</span>
								{option.detail !== undefined && <span className="text-[11.5px] text-fg3">{option.detail}</span>}
								{option.value === value && <CheckIcon className="size-3.5" />}
							</CommandItem>
						))}
					</CommandList>
					{footer !== undefined && <div className="border-t border-line2 px-3 py-2 text-[12px] text-fg3">{footer}</div>}
				</Command>
			</PopoverContent>
		</Popover>
	);
}
