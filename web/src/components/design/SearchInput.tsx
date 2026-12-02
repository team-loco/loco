import { SearchIcon, XIcon } from "lucide-react";

import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/design/InputGroup";
import { Kbd } from "@/components/design/Kbd";
import { cn } from "@/lib/utils";

function SearchInput({
	className,
	onClear,
	...props
}: React.ComponentProps<typeof InputGroupInput> & { onClear?: () => void }) {
	return (
		<InputGroup
			className={cn(
				"h-7.5 has-[[data-slot=input-group-control]:focus-visible]:ring-0 has-[>[data-align=inline-start]]:[&>input]:pl-2",
				className,
			)}
		>
			<InputGroupAddon>
				<SearchIcon />
			</InputGroupAddon>
			<InputGroupInput className="pr-2 text-[13px] md:text-[13px]" {...props} />
			{onClear !== undefined && props.value !== "" && (
				<InputGroupAddon align="inline-end" className="pr-1.5">
					<button
						type="button"
						aria-label="Clear search"
						data-slot="search-clear"
						onClick={onClear}
						className="flex size-5 items-center justify-center rounded-sm hover:text-foreground"
					>
						<XIcon className="size-3" />
					</button>
				</InputGroupAddon>
			)}
			{props["aria-keyshortcuts"] === "/" && (
				<InputGroupAddon align="inline-end" className="pr-1.5">
					<Kbd aria-hidden="true" className="size-5.5 justify-center p-0 text-[12.5px]">
						/
					</Kbd>
				</InputGroupAddon>
			)}
		</InputGroup>
	);
}

export { SearchInput };
