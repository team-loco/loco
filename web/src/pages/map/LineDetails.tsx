import type { MapEdge } from "./graph";
import { ReferenceList, Unresolved } from "./References";

export function LineDetails({ caller, target, edge }: { caller: string; target: string; edge: MapEdge }) {
	const verb = edge.kind === "traffic" ? "calls" : "reads from";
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
	if (line.kind === "traffic")
		return line.failing && <span className="text-[12px] text-bad-fg">Most calls failing</span>;
	return (
		<>
			<ReferenceList references={line.references} />
			{line.unresolved.length > 0 && <Unresolved target={target} regions={line.unresolved} />}
		</>
	);
}
