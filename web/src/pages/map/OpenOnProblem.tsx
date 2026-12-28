import { useState, type ReactNode } from "react";

import { isTrouble } from "@/pages/resources/row-status";

import type { MapLayout, MapSize } from "./geometry";
import { INTERNET, isBad, type Graph } from "./graph";

/** Where the leftmost box that is failing, or ends a flagged line, sits, if any does. */
function firstProblem(graph: Graph, layout: MapLayout) {
	const flagged = new Set(graph.edges.flatMap((edge) => (isBad(edge) ? [edge.from, edge.to] : [])));
	return graph.nodes
		.filter(({ id, status }) => (status !== undefined && isTrouble(status)) || flagged.has(id))
		.flatMap(({ id }) => layout.positions.get(id) ?? [])
		.toSorted((a, b) => a.x - b.x || a.y - b.y)[0];
}

/** The top left of what is drawn. The Internet's place is left out while no line comes from it. */
function corner(graph: Graph, layout: MapLayout) {
	const empty = layout.positions.has(INTERNET) && !graph.edges.some((edge) => edge.from === INTERNET);
	if (!empty) return layout;
	const boxes = graph.nodes.flatMap(({ id }) => layout.positions.get(id) ?? []);
	return { x: Math.min(...boxes.map(({ x }) => x)), y: Math.min(...boxes.map(({ y }) => y)) };
}

/**
 * A scroller's content, which opens the scroller on the first problem, or on its top left. It places the scroller
 * once: a later change leaves the reader where they are. One that doesn't scroll upwards opens at its top.
 */
export function OpenOnProblem({
	graph,
	layout,
	size,
	zoom,
	className,
	children,
}: {
	graph: Graph;
	layout: MapLayout;
	size: MapSize;
	zoom: number;
	className: string;
	children: ReactNode;
}) {
	const [open] = useState(() => {
		const at = firstProblem(graph, layout) ?? corner(graph, layout);
		const [left, top] = [(at.x - layout.x - size.margin) * zoom, (at.y - layout.y - size.margin) * zoom];
		return (content: HTMLElement | null) => {
			const scroller = content?.parentElement;
			if (scroller) scroller.scrollTo(left, getComputedStyle(scroller).overflowY === "hidden" ? 0 : top);
		};
	});
	return (
		<div ref={open} className={className}>
			{children}
		</div>
	);
}
