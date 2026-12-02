import {
	Tooltip,
	TooltipContent as TooltipContentBase,
	TooltipProvider,
	TooltipTrigger,
	createTooltipHandle,
} from "@/components/ui/tooltip";
import { cn } from "@/lib/utils";
import { Tooltip as TooltipPrimitive } from "@base-ui/react/tooltip";

const SURFACE =
	"rounded-lg border border-line bg-background px-[9px] py-[5px] text-[12.5px] text-foreground shadow-popover";

function TooltipContent({ className, ...props }: React.ComponentProps<typeof TooltipContentBase>) {
	return <TooltipContentBase className={cn(SURFACE, "[&>[data-side]]:hidden", className)} {...props} />;
}

/** Tooltip content placed against an element the caller picks, for one tooltip shared by many elements. */
function AnchoredTooltipContent({
	anchor,
	className,
	...props
}: TooltipPrimitive.Popup.Props & { anchor: Element | null }) {
	return (
		<TooltipPrimitive.Portal>
			<TooltipPrimitive.Positioner anchor={anchor} side="top" sideOffset={4} className="isolate z-50">
				<TooltipPrimitive.Popup
					className={cn(
						"z-50 inline-flex w-fit origin-(--transform-origin) data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95",
						SURFACE,
						className,
					)}
					{...props}
				/>
			</TooltipPrimitive.Positioner>
		</TooltipPrimitive.Portal>
	);
}

export { AnchoredTooltipContent, Tooltip, TooltipContent, TooltipProvider, TooltipTrigger, createTooltipHandle };
