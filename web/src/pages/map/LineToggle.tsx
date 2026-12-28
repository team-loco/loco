import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { LINE_KINDS, type LineKind } from "@/lib/routes";

const LABELS: Record<LineKind, string> = { traffic: "Traffic", variables: "Variables" };

export function LineToggle({ value, onChange }: { value: LineKind; onChange: (kind: LineKind) => void }) {
	return (
		<ToggleGroup
			variant="segmented"
			aria-label="Lines"
			value={[value]}
			onValueChange={(next: string[]) => {
				const picked = LINE_KINDS.find((kind) => kind === next[0]);
				if (picked !== undefined) onChange(picked);
			}}
		>
			{LINE_KINDS.map((kind) => (
				<ToggleGroupItem key={kind} value={kind}>
					{LABELS[kind]}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
}
