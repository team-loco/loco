import { graphlib, layout } from "@dagrejs/dagre";

import { CARD_SIZE, lineKey, type Curve, type MapLayout, type MapSize, type Point } from "./geometry";

/** Past this many boxes the cheaper of dagre's two compact rankings keeps the page responsive. */
const LARGE = 300;
/** Columns the grid of unconnected boxes has at least. */
const GRID_COLUMNS = 4;
/** Room a box's side keeps free of line ends, split above and below. */
const PORT_PADDING = 14;
/** The height of an arrowhead; ends closer than this share one. */
const ARROW = 8;
/**
 * A card-sized gap between columns is this much of its steepest line, or this much per line, and at most twice as wide.
 * Smaller boxes scale it down with their gap.
 */
const STEEPNESS = 0.4;
const PER_LINE = 6;
const WIDEST = 2;

interface Box {
	id: string;
	name: string;
}

interface Link {
	from: string;
	to: string;
}

const compare = (a: string, b: string) => Number(a > b) - Number(a < b);
const names = new Intl.Collator(undefined, { numeric: true });

/** A curve that leaves and arrives level. */
function bend(from: Point, to: Point): Curve {
	const half = (to.x - from.x) / 2;
	return [from, { x: from.x + half, y: from.y }, { x: to.x - half, y: to.y }, to];
}

/** The height of dagre's polyline at x. */
function heightAt(points: readonly Point[], x: number): number {
	for (let i = 1; i < points.length; i++) {
		const [a, b] = [points[i - 1]!, points[i]!];
		if (x < Math.min(a.x, b.x) || x > Math.max(a.x, b.x)) continue;
		return a.x === b.x ? a.y : a.y + ((b.y - a.y) * (x - a.x)) / (b.x - a.x);
	}
	return points.at(-1)!.y;
}

/** A box's own loop: up from its top edge, round the corner and squarely into its right side. */
function loop(at: Point, { width, height }: MapSize): Curve[] {
	const [out, radius] = [18, 7];
	const top = at.y - out;
	const right = at.x + width + out;
	const x = at.x + width - 24;
	const y = at.y + height * 0.35;
	const straight = (a: Point, b: Point): Curve => [
		a,
		{ x: (2 * a.x + b.x) / 3, y: (2 * a.y + b.y) / 3 },
		{ x: (a.x + 2 * b.x) / 3, y: (a.y + 2 * b.y) / 3 },
		b,
	];
	const corner = (a: Point, c: Point, b: Point): Curve => [a, c, c, b];
	return [
		straight({ x, y: at.y }, { x, y: top + radius }),
		corner({ x, y: top + radius }, { x, y: top }, { x: x + radius, y: top }),
		straight({ x: x + radius, y: top }, { x: right - radius, y: top }),
		corner({ x: right - radius, y: top }, { x: right, y: top }, { x: right, y: top + radius }),
		straight({ x: right, y: top + radius }, { x: right, y: y - radius }),
		corner({ x: right, y: y - radius }, { x: right, y }, { x: right - radius, y }),
		straight({ x: right - radius, y }, { x: at.x + width, y }),
	];
}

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

interface End {
	key: string;
	id: string;
	/** 1 for a box's right side, -1 for its left. */
	side: number;
	/** The height the line heads to from here. */
	toward: number;
	/** Whether the line's arrowhead is here. */
	arrow: boolean;
	y: number;
}

/**
 * Spreads the ends on each side of each box, in the order of where their lines go, so they don't cross there.
 * Arrowheads with no room to stand apart become one.
 */
function spread(ends: readonly End[], { height }: MapSize) {
	const sides = Map.groupBy(ends, (end) => `${String(end.side)}${end.id}`);
	for (const side of sides.values()) {
		const step = Math.min(height / 4, (height - PORT_PADDING) / Math.max(1, side.length - 1));
		side
			.toSorted((a, b) => a.toward - b.toward || compare(a.key, b.key))
			.forEach((end, i) => {
				if (end.arrow && step < ARROW) return;
				end.y += (i - (side.length - 1) / 2) * step;
			});
	}
}

/** The connected boxes and their lines, as wide between columns as the lines there need. */
function connect(ids: readonly string[], links: readonly Link[], size: MapSize) {
	const { width, height, ranksep, margin } = size;
	const between = links.filter(({ from, to }) => from !== to);
	const graph = columnsOf(ids, between, size);
	const node = (id: string) => graph.node(id) as Point;
	const place = places(ids, between, node);
	const centre = (id: string) => node(place.get(id)!);
	const columns = [...new Set(ids.map((id) => centre(id).x))].toSorted((a, b) => a - b);

	const routes = between.map(({ from, to }) => {
		const [a, b] = [centre(from), centre(to)];
		const key = lineKey(from, to);
		const [v, w] = [place.get(from)!, place.get(to)!];
		const { points } = graph.edge(v, w, lineKey(v, w)) as { points: Point[] };
		const side = Math.sign(b.x - a.x);
		// The columns the line passes, in the order it reaches them, and the height dagre keeps free in each.
		const passed = columns
			.filter((x) => x > Math.min(a.x, b.x) && x < Math.max(a.x, b.x))
			.toSorted((p, q) => side * (p - q))
			.map((x) => ({ x, y: heightAt(points, x) }));
		const start = { id: from, key, side, toward: passed[0]?.y ?? b.y, arrow: false, y: a.y };
		const end = { id: to, key, side: -side, toward: passed.at(-1)?.y ?? a.y, arrow: true, y: b.y };
		return { key, passed, start, end, side, from: a.x, to: b.x };
	});
	spread(
		routes.flatMap(({ start, end }) => [start, end]),
		size,
	);

	// How steep the steepest line across each gap between columns is, and how many cross it.
	const gaps = columns.slice(1).map(() => ({ rise: 0, count: 0 }));
	for (const { passed, start, end, from, to } of routes) {
		const stops = [{ x: from, y: start.y }, ...passed, { x: to, y: end.y }];
		stops.slice(1).forEach((stop, i) => {
			const gap = gaps[columns.indexOf(Math.min(stop.x, stops[i]!.x))]!;
			gap.rise = Math.max(gap.rise, Math.abs(stop.y - stops[i]!.y));
			gap.count++;
		});
	}
	const shifts = [0];
	for (const { rise, count } of gaps) {
		const needed = Math.max(rise * STEEPNESS, count * PER_LINE);
		const wanted = Math.max(ranksep, (needed * ranksep) / CARD_SIZE.ranksep);
		shifts.push(shifts.at(-1)! + Math.min(wanted, ranksep * WIDEST) - ranksep);
	}
	const moved = (x: number) => x + shifts[columns.indexOf(x)]!;

	const positions = new Map<string, Point>(
		ids.map((id) => {
			const at = centre(id);
			return [id, { x: moved(at.x) - width / 2, y: at.y - height / 2 }];
		}),
	);
	const lines = new Map<string, readonly Curve[]>(
		routes.map(({ key, passed, start, end, side, from, to }) => {
			const curves: Curve[] = [];
			let at = { x: moved(from) + (side * width) / 2, y: start.y };
			// Level across the whole width of each column passed, so the line stays clear of its boxes.
			for (const column of passed) {
				const enter = { x: moved(column.x) - (side * width) / 2, y: column.y };
				const leave = { x: moved(column.x) + (side * width) / 2, y: column.y };
				curves.push(bend(at, enter), bend(enter, leave));
				at = leave;
			}
			curves.push(bend(at, { x: moved(to) - (side * width) / 2, y: end.y }));
			return [key, curves];
		}),
	);
	for (const { from, to } of links) if (from === to) lines.set(lineKey(from, to), loop(positions.get(from)!, size));

	// dagre's bounds leave out the lines, so the margin is taken from everything drawn.
	const heights = [
		...[...positions.values()].flatMap(({ y }) => [y, y + height]),
		...[...lines.values()].flatMap((curves) => curves.flatMap((curve) => curve.map(({ y }) => y))),
	];
	const [highest, lowest] = heights.reduce(([a, b], y) => [Math.min(a, y), Math.max(b, y)], [Infinity, -Infinity]);
	const drop = margin - highest;
	const lower = ({ x, y }: Point) => ({ x, y: y + drop });
	return {
		positions: new Map([...positions].map(([id, at]) => [id, lower(at)])),
		lines: new Map(
			[...lines].map(([key, curves]) => [
				key,
				curves.map(([a, b, c, d]): Curve => [lower(a), lower(b), lower(c), lower(d)]),
			]),
		),
		width: (graph.graph() as { width: number }).width + shifts.at(-1)!,
		height: lowest + drop + margin,
	};
}

/**
 * Referring boxes sit left of what they read, placed by dagre; boxes with no line fill a grid underneath. The result
 * depends on the sets of boxes and lines alone, not on their order.
 */
export function layoutMap(boxes: readonly Box[], links: readonly Link[], size: MapSize): MapLayout {
	const { width, height, ranksep, nodesep, margin } = size;
	const ids = boxes.toSorted((a, b) => names.compare(a.name, b.name) || compare(a.id, b.id)).map((box) => box.id);
	const ordered = links.toSorted((a, b) => compare(a.from, b.from) || compare(a.to, b.to));
	const linked = new Set(ordered.flatMap(({ from, to }) => [from, to]));
	const connected = ids.filter((id) => linked.has(id));
	const drawn =
		connected.length === 0
			? { positions: new Map<string, Point>(), lines: new Map<string, readonly Curve[]>(), width: 0, height: 0 }
			: connect(connected, ordered, size);

	const loose = ids.filter((id) => !linked.has(id));
	const fitting = Math.floor((drawn.width - 2 * margin + nodesep) / (width + nodesep));
	const across = Math.min(loose.length, Math.max(GRID_COLUMNS, fitting));
	const gridWidth = across === 0 ? 0 : across * (width + nodesep) - nodesep + 2 * margin;
	const total = Math.max(drawn.width, gridWidth);
	// The narrower of the drawing and the grid sits in the middle of the other.
	const shift = (total - drawn.width) / 2;
	const right = ({ x, y }: Point) => ({ x: x + shift, y });
	const positions = new Map([...drawn.positions].map(([id, at]) => [id, right(at)]));
	const lines = new Map(
		[...drawn.lines].map(([key, curves]) => [
			key,
			curves.map(([a, b, c, d]): Curve => [right(a), right(b), right(c), right(d)]),
		]),
	);
	const top = connected.length === 0 ? margin : drawn.height - margin + ranksep / 2;
	loose.forEach((id, i) => {
		const x = (total - gridWidth) / 2 + margin + (i % across) * (width + nodesep);
		positions.set(id, { x, y: top + Math.floor(i / across) * (height + nodesep) });
	});
	const rows = Math.ceil(loose.length / Math.max(1, across));
	const bottom = rows === 0 ? drawn.height : top + rows * (height + nodesep) - nodesep + margin;
	return { positions, lines, width: total, height: bottom };
}
