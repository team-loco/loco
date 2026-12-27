import {
	ComboboxContent as ContentBase,
	ComboboxItem as ItemBase,
	ComboboxList as ListBase,
} from "@/components/ui/combobox";
import { Combobox as ComboboxPrimitive } from "@base-ui/react";
import { cn } from "@/lib/utils";
export {
	Combobox,
	ComboboxTrigger,
	ComboboxChipsInput,
	ComboboxGroup,
	ComboboxLabel,
	ComboboxEmpty,
	useComboboxAnchor,
} from "@/components/ui/combobox";

export function ComboboxContent({ className, ...props }: React.ComponentProps<typeof ContentBase>) {
	return (
		<ContentBase
			className={cn(
				"min-w-(--anchor-width) rounded-card border border-line bg-popover p-1 text-foreground shadow-popover ring-0 dark:border-line2",
				className,
			)}
			{...props}
		/>
	);
}
/** Pressing a button in the list leaves focus in the input. The input scrolls into view when focus comes back to it, which moves the button before the click lands. */
export function ComboboxList({ className, ...props }: React.ComponentProps<typeof ListBase>) {
	return (
		<ListBase
			className={cn("max-h-[min(320px,var(--available-height))] overflow-y-auto p-0", className)}
			onMouseDown={(event) => {
				if (event.target instanceof Element && event.target.closest("button") !== null) event.preventDefault();
			}}
			{...props}
		/>
	);
}
export function ComboboxItem({ className, ...props }: React.ComponentProps<typeof ItemBase>) {
	return (
		<ItemBase
			className={cn(
				"cursor-pointer data-disabled:pointer-events-auto data-disabled:cursor-not-allowed min-h-8 gap-2.5 rounded-sm px-2 text-[12.5px] text-foreground data-highlighted:bg-panel data-highlighted:text-foreground dark:data-highlighted:bg-panel2 data-disabled:text-fg4",
				className,
			)}
			{...props}
		/>
	);
}

/** Search inside a popup uses the popup's border, without a second framed input. */
export function ComboboxInput({ className, ...props }: React.ComponentProps<typeof ComboboxPrimitive.Input>) {
	return (
		<ComboboxPrimitive.Input
			className={cn(
				"h-9 w-full min-w-0 border-0 bg-transparent p-0 text-[13px] text-foreground outline-none placeholder:text-fg4 focus-visible:ring-0",
				className,
			)}
			{...props}
		/>
	);
}
