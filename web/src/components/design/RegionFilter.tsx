import { CheckIcon, GlobeIcon } from "lucide-react";

import { Button } from "./Button";
import { CommandItem } from "./Command";
import { FilterPopover } from "./FilterPopover";

/** A searchable multi-select of regions; none selected means all of them. */
export function RegionFilter({
	regions,
	selected,
	colors,
	custom = false,
	onChange,
}: {
	regions: string[];
	selected: string[];
	/** A swatch per region; without it the list shows names only. */
	colors?: Map<string, string> | undefined;
	/** The page's query is one this list can't show; choosing replaces it. */
	custom?: boolean;
	onChange: (regions: string[]) => void;
}) {
	let value = "All regions";
	if (selected.length === 1) value = selected[0] ?? value;
	if (selected.length > 1) value = `${selected.length.toString()} regions`;
	if (custom) value = "";
	const choices = [...new Set([...regions, ...selected])].toSorted();
	return (
		<FilterPopover
			icon={<GlobeIcon />}
			label="Regions"
			value={value}
			placeholder="Search regions…"
			width="w-max min-w-(--anchor-width) max-w-[min(20rem,calc(100vw-32px))]"
		>
			{(close) => (
				<>
					<CommandItem
						value="all"
						onSelect={() => {
							onChange([]);
							close();
						}}
					>
						<span>All regions</span>
						{selected.length === 0 && !custom && <CheckIcon />}
					</CommandItem>
					{choices.map((region) => (
						<CommandItem
							key={region}
							value={region}
							onSelect={() => {
								onChange(
									selected.includes(region) ? selected.filter((item) => item !== region) : [...selected, region],
								);
							}}
						>
							{colors !== undefined && (
								<span className="size-2 rounded-[2px]" style={{ background: colors.get(region) }} />
							)}
							<span className="min-w-0 truncate font-mono text-[12px]">{region}</span>
							{selected.includes(region) && <CheckIcon />}
						</CommandItem>
					))}
					{selected.length > 0 && (
						<Button
							variant="ghost"
							size="xs"
							onClick={() => {
								onChange([]);
								close();
							}}
						>
							Clear regions
						</Button>
					)}
				</>
			)}
		</FilterPopover>
	);
}
