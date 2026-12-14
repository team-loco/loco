import { CopyButton } from "@/components/design/CopyButton";
import { InlineCode } from "@/components/design/InlineCode";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { shortImageRef } from "@/lib/image";

/** An image as inline code: the short form is shown, the tooltip and copy button carry the full reference. */
export function ImageRef({ image }: { image: string }) {
	if (image === "") return <span className="text-fg3">—</span>;
	return (
		<span className="group/image inline-flex max-w-full min-w-0 items-center gap-1">
			<Tooltip>
				<TooltipTrigger render={<span className="min-w-0 truncate" />}>
					<InlineCode className="whitespace-nowrap">{shortImageRef(image)}</InlineCode>
				</TooltipTrigger>
				<TooltipContent className="font-mono text-[11.5px] [overflow-wrap:anywhere]">{image}</TooltipContent>
			</Tooltip>
			<span className="opacity-0 transition-opacity group-focus-within/image:opacity-100 group-hover/image:opacity-100">
				<CopyButton text={image} label="Copy image" />
			</span>
		</span>
	);
}
