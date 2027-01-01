import { useState, type ReactNode } from "react";

import { isTrouble } from "@/pages/resources/row-status";

import type { MapLayout, MapSize } from "./geometry";
import { isBad, type Graph } from "./graph";

/** Where the leftmost box that is failing, or ends a flagged line, sits, if any does. */
function firstProblem(graph: Graph, layout: MapLayout) {
	const flagged = new Set(graph.edges.flatMap((edge) => (isBad(edge) ? [edge.from, edge.to] : [])));
	return graph.nodes
		.filter(({ id, status }) => (status !== undefined && isTrouble(status)) || flagged.has(id))
		.flatMap(({ id }) => layout.positions.get(id) ?? [])
		.toSorted((a, b) => a.x - b.x || a.y - b.y)[0];
}

/**
 * A flex scroller's content, in the middle when there is room. It opens the scroller on the first problem, or on its
 * top left. It places the scroller once: a later change leaves the reader where they are. One that doesn't scroll
 * upwards opens at its top.
 */
export function OpenOnProblem({
	graph,
	layout,
	size,
	zoom,
	children,
}: {
	graph: Graph;
	layout: MapLayout;
	size: MapSize;
	zoom: number;
	children: ReactNode;
}) {
	const [open] = useState(() => {
		const at = firstProblem(graph, layout) ?? layout;
		const [left, top] = [(at.x - layout.x - size.margin) * zoom, (at.y - layout.y - size.margin) * zoom];
		return (content: HTMLElement | null) => {
			const scroller = content?.parentElement;
			if (scroller) scroller.scrollTo(left, getComputedStyle(scroller).overflowY === "hidden" ? 0 : top);
		};
	});
	return (
		<div ref={open} className="m-auto shrink-0">
			{children}
		</div>
	);
}
