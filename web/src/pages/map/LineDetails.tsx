import type { MapEdge, MapNode } from "./graph";
import { ReferenceList, Unresolved } from "./References";

export function LineDetails({ caller, target, edge }: { caller: MapNode; target: MapNode; edge: MapEdge }) {
	return (
		<>
			<span className="text-[13px] font-medium break-words">
				{caller.resource.name} reads from {target.resource.name}
			</span>
			<ReferenceList references={edge.references} />
			{edge.unresolved.length > 0 && <Unresolved target={target.resource.name} regions={edge.unresolved} />}
		</>
	);
}
