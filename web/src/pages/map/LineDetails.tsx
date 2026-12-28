import type { MapEdge } from "./graph";
import { ReferenceList, Unresolved } from "./References";

export function LineDetails({ caller, target, edge }: { caller: string; target: string; edge: MapEdge }) {
	const verb = edge.kind === "traffic" ? "calls" : "reads from";
	return (
		<>
			<span className="text-[13px] font-medium break-words">
				{caller} {verb} {target}
			</span>
			{edge.kind === "traffic" ? (
				edge.failing && <span className="text-[12px] text-bad-fg">Most calls failing</span>
			) : (
				<>
					<ReferenceList references={edge.references} />
					{edge.unresolved.length > 0 && <Unresolved target={target} regions={edge.unresolved} />}
				</>
			)}
		</>
	);
}
