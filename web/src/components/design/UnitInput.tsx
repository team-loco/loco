import type { ReactNode } from "react";

import { Field } from "@/components/design/Field";
import { InputGroup, InputGroupAddon, InputGroupInput, InputGroupText } from "@/components/design/InputGroup";

/** A whole number with its unit beside it. */
export function UnitInput({
	label,
	unit,
	value,
	error,
	locked,
	reserve = true,
	describedBy,
	placeholder,
	hideLabel = false,
	onChange,
}: {
	label: string;
	unit: string;
	value: string;
	error: ReactNode;
	locked: boolean;
	reserve?: boolean;
	describedBy?: string | undefined;
	placeholder?: string | undefined;
	/** Under a heading that already names the field. */
	hideLabel?: boolean;
	onChange: (value: string) => void;
}) {
	return (
		<Field label={hideLabel ? <span className="sr-only">{label}</span> : label} error={error} reserve={reserve}>
			<InputGroup>
				<InputGroupInput
					className="font-mono"
					inputMode="numeric"
					aria-label={label}
					value={value}
					placeholder={placeholder}
					disabled={locked}
					aria-describedby={describedBy}
					aria-invalid={error !== undefined && error !== null}
					onChange={(e) => {
						onChange(e.target.value);
					}}
				/>
				<InputGroupAddon
					align="inline-end"
					className="h-full self-stretch rounded-r-[inherit] border-l border-line2 bg-panel px-2.5"
				>
					<InputGroupText>{unit}</InputGroupText>
				</InputGroupAddon>
			</InputGroup>
		</Field>
	);
}
