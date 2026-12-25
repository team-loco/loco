import { Popover as PopoverPrimitive } from "@base-ui/react/popover";

import {
	Popover,
	PopoverContent as PopoverContentBase,
	PopoverTrigger as PopoverTriggerBase,
} from "@/components/ui/popover";
import { cn } from "@/lib/utils";

function PopoverTrigger({ className, ...props }: React.ComponentProps<typeof PopoverTriggerBase>) {
	return (
		<PopoverTriggerBase
			className={cn(
				"cursor-pointer disabled:pointer-events-auto disabled:cursor-not-allowed data-disabled:cursor-not-allowed",
				className,
			)}
			{...props}
		/>
	);
}

function PopoverContent({ className, ...props }: React.ComponentProps<typeof PopoverContentBase>) {
	return (
		<PopoverContentBase
			className={cn(
				"rounded-overlay border border-line bg-popover text-[13px] text-foreground shadow-popover ring-0 dark:border-line2",
				className,
			)}
			{...props}
		/>
	);
}

/** Connects triggers outside a popover to it, so many of them share one. */
const createPopoverHandle = PopoverPrimitive.createHandle;

export { Popover, PopoverContent, PopoverTrigger, createPopoverHandle };
