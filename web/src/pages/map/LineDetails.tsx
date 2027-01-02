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
			{edge.kind === "variables" && <ReferenceList references={edge.references} />}
			<LineProblem line={edge} target={target} />
		</>
	);
}

/** What is wrong with a line. */
export function LineProblem({ line, target }: { line: MapEdge; target: string }) {
	if (line.kind !== "variables" || line.unresolved.length === 0) return null;
	return <Unresolved target={target} regions={line.unresolved} />;
}
