import { CellText } from "./DataTable";

/** A value whose data failed to load. */
export function Unavailable({ what }: { what: string }) {
	return (
		<span title={`Failed to load ${what}`}>
			<CellText text="Unavailable" className="font-mono text-[12px] text-err" />
		</span>
	);
}
