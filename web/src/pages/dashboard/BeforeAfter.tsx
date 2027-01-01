import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";

/** Switches between the layout as it was before the changes and the one with them. */
export function BeforeAfter({ before, onChange }: { before: boolean; onChange: (before: boolean) => void }) {
	return (
		<ToggleGroup
			variant="segmented"
			aria-label="Layout"
			value={[before ? "before" : "after"]}
			onValueChange={(next: string[]) => {
				if (next[0] !== undefined) onChange(next[0] === "before");
			}}
		>
			<ToggleGroupItem value="before">Before</ToggleGroupItem>
			<ToggleGroupItem value="after">After</ToggleGroupItem>
		</ToggleGroup>
	);
}
