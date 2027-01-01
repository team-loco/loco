import type { MapEdge } from "./graph";
import { ReferenceList, Unresolved } from "./References";

const VERBS = { traffic: "calls", variables: "reads from", volume: "uses" } as const;

export function LineDetails({ caller, target, edge }: { caller: string; target: string; edge: MapEdge }) {
	const verb = VERBS[edge.kind];
	return (
		<>
			<span className="text-[13px] font-medium break-words">
				{caller} {verb} {target}
			</span>
			<LineNote line={edge} target={target} />
		</>
	);
}

/** What is wrong with a line, and what it stands for when that is more than its two ends. */
export function LineNote({ line, target }: { line: MapEdge; target: string }) {
	if (line.kind !== "variables") return null;
	return (
		<>
			<ReferenceList references={line.references} />
			{line.unresolved.length > 0 && <Unresolved target={target} regions={line.unresolved} />}
		</>
	);
}
