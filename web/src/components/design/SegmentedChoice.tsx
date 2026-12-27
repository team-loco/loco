import { cn } from "@/lib/utils";

import { ToggleGroup, ToggleGroupItem } from "./ToggleGroup";

const NARROW_COLUMNS = ["grid-cols-1", "grid-cols-2", "grid-cols-3", "grid-cols-4"];

export function SegmentedChoice({
	label,
	options,
	value,
	onChange,
	disabled = false,
	clearable = false,
	describedBy,
	className,
}: {
	label: string;
	options: readonly { value: string; label: string; disabled?: boolean }[];
	value: string;
	onChange: (value: string) => void;
	disabled?: boolean;
	clearable?: boolean;
	describedBy?: string | undefined;
	className?: string;
}) {
	return (
		// Narrow screens cannot fit a row of sizes, so the options fill an even grid of up to four columns there.
		<ToggleGroup
			variant="segmented"
			aria-label={label}
			aria-describedby={describedBy}
			className={cn("grid w-full sm:flex sm:w-max", NARROW_COLUMNS[Math.min(options.length, 4) - 1], className)}
			value={value === "" ? [] : [value]}
			disabled={disabled}
			onValueChange={(next: string[]) => {
				const picked = next[0];
				// Without clearable a control always has one choice, so clicking the chosen one keeps it.
				if (picked !== undefined) onChange(picked);
				else if (clearable) onChange("");
			}}
		>
			{options.map((o) => (
				<ToggleGroupItem key={o.value} value={o.value} disabled={o.disabled === true}>
					{o.label}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
}
