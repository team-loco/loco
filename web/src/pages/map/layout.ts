import { graphlib, layout } from "@dagrejs/dagre";

import { relink } from "./arrange";
import { lineKey, type MapLayout, type MapSize, type Point } from "./geometry";
import { compare, type Link } from "./route";

/** Past this many boxes the cheaper of dagre's two compact rankings keeps the page responsive. */
const LARGE = 300;
/** Columns the grid of unconnected boxes has at least. */
const GRID_COLUMNS = 4;

interface Box {
	id: string;
	name: string;
	/** The Internet calls it, so it goes first in the grid, next to the Internet's box. */
	public: boolean;
}

const names = new Intl.Collator(undefined, { numeric: true });

/** The boxes as a walk along the lines meets them, starting from those nothing reads. */
function walked(ids: readonly string[], links: readonly Link[]): string[] {
	const next = Map.groupBy(links, (link) => link.from);
	const read = new Set(links.map((link) => link.to));
	const met = new Set<string>();
	const visit = (id: string) => {
		if (met.has(id)) return;
		met.add(id);
		for (const { to } of next.get(id) ?? []) visit(to);
	};
	for (const start of [...ids.filter((box) => !read.has(box)), ...ids]) visit(start);
	return [...met];
}

/** dagre's columns, given the boxes in the reverse of the walk, which crosses fewer lines than by name. */
function columnsOf(ids: readonly string[], links: readonly Link[], size: MapSize) {
	const { width, height, ranksep, nodesep, edgesep, margin } = size;
	const graph = new graphlib.Graph({ multigraph: true });
	graph.setGraph({
		rankdir: "LR",
		ranker: ids.length > LARGE ? "tight-tree" : "network-simplex",
		ranksep,
		nodesep,
		edgesep,
		marginx: margin,
		marginy: margin,
	});
	graph.setDefaultEdgeLabel(() => ({}));
	const order = walked(ids, links).toReversed();
	const rank = new Map(order.map((id, i) => [id, i]));
	for (const id of order) graph.setNode(id, { width, height });
	for (const { from, to } of links.toSorted((a, b) => rank.get(a.from)! - rank.get(b.from)!))
		graph.setEdge(from, to, {}, lineKey(from, to));
	layout(graph);
	return graph;
}

/** Which of dagre's places each box takes: boxes with the same lines in one column go down it in the order given. */
function places(ids: readonly string[], links: readonly Link[], at: (id: string) => Point): Map<string, string> {
	const reads = Map.groupBy(links, (link) => link.from);
	const readers = Map.groupBy(links, (link) => link.to);
	const alike = Map.groupBy(ids, (id) =>
		JSON.stringify([
			at(id).x,
			(reads.get(id) ?? []).map((link) => link.to).toSorted(compare),
			(readers.get(id) ?? []).map((link) => link.from).toSorted(compare),
		]),
	);
	return new Map(
		[...alike.values()].flatMap((group) => {
			const down = group.toSorted((a, b) => at(a).y - at(b).y);
			return group.map((id, i) => [id, down[i]!] as const);
		}),
	);
}

/** The connected boxes in dagre's columns, and the room they take with a margin around them. */
function connect(ids: readonly string[], links: readonly Link[], size: MapSize) {
	const graph = columnsOf(ids, links, size);
	const node = (id: string) => graph.node(id) as Point;
	const place = places(ids, links, node);
	const positions = new Map(
		ids.map((id) => {
			const centre = node(place.get(id)!);
			return [id, { x: centre.x - size.width / 2, y: centre.y - size.height / 2 }];
		}),
	);
	const { width, height } = graph.graph() as { width: number; height: number };
	return { positions, width, height };
}

/**
 * Referring boxes sit left of what they read, placed by dagre; boxes with no line fill a grid underneath, the public
 * ones first. The result depends on the sets of boxes and lines alone, not on their order.
 */
export function layoutMap(boxes: readonly Box[], links: readonly Link[], size: MapSize): MapLayout {
	const { width, height, ranksep, nodesep, margin } = size;
	const ids = boxes
		.toSorted((a, b) => Number(b.public) - Number(a.public) || names.compare(a.name, b.name) || compare(a.id, b.id))
		.map((box) => box.id);
	const ordered = links.toSorted((a, b) => compare(a.from, b.from) || compare(a.to, b.to));
	const linked = new Set(ordered.flatMap(({ from, to }) => [from, to]));
	const connected = ids.filter((id) => linked.has(id));
	const drawn =
		connected.length === 0
			? { positions: new Map<string, Point>(), width: 0, height: 0 }
			: connect(connected, ordered, size);

	const loose = ids.filter((id) => !linked.has(id));
	const fitting = Math.floor((drawn.width - 2 * margin + nodesep) / (width + nodesep));
	const across = Math.min(loose.length, Math.max(GRID_COLUMNS, fitting));
	const gridWidth = across === 0 ? 0 : across * (width + nodesep) - nodesep + 2 * margin;
	const total = Math.max(drawn.width, gridWidth);
	// The narrower of the drawing and the grid sits in the middle of the other.
	const shift = (total - drawn.width) / 2;
	const positions = new Map([...drawn.positions].map(([id, { x, y }]) => [id, { x: x + shift, y }]));
	const top = connected.length === 0 ? margin : drawn.height - margin + ranksep / 2;
	loose.forEach((id, i) => {
		const x = (total - gridWidth) / 2 + margin + (i % across) * (width + nodesep);
		positions.set(id, { x, y: top + Math.floor(i / across) * (height + nodesep) });
	});
	// A map with placed boxes has every box at whole pixels, so the first move shifts none of the others.
	const whole = new Map([...positions].map(([id, { x, y }]) => [id, { x: Math.round(x), y: Math.round(y) }]));
	return relink({ positions: whole, size }, ordered);
}
