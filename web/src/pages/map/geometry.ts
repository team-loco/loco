/** Box size and the gaps dagre keeps around boxes and lines. */
export interface MapSize {
	width: number;
	height: number;
	/** Between columns. */
	ranksep: number;
	/** Between boxes in a column. */
	nodesep: number;
	/** Between lines passing a column. */
	edgesep: number;
	margin: number;
}

export const CARD_SIZE: MapSize = {
	width: 190,
	height: 64,
	ranksep: 90,
	nodesep: 36,
	edgesep: 24,
	margin: 44,
};
export const PILL_SIZE: MapSize = {
	width: 128,
	height: 38,
	ranksep: 40,
	nodesep: 18,
	edgesep: 14,
	margin: 14,
};

export interface Point {
	x: number;
	y: number;
}

/** The corners of a line of level and upright stretches, its two ends included. */
export type Line = readonly Point[];

/** A part of the map, from its top left corner. */
export interface Area extends Point {
	width: number;
	height: number;
}

/** Everything drawn, and the area that holds it. */
export interface MapLayout extends Area {
	/** Each box's top left corner. */
	positions: ReadonlyMap<string, Point>;
	/** Each line, under `lineKey`. */
	lines: ReadonlyMap<string, Line>;
	size: MapSize;
}

/** The smallest area that holds both. */
export function join(a: Area, b: Area): Area {
	const [x, y] = [Math.min(a.x, b.x), Math.min(a.y, b.y)];
	const [right, bottom] = [Math.max(a.x + a.width, b.x + b.width), Math.max(a.y + a.height, b.y + b.height)];
	return { x, y, width: right - x, height: bottom - y };
}

/** The key a line's curves are held under. */
export const lineKey = (from: string, to: string) => `${from}:${to}`;

/** How far from a corner a line starts to turn. */
const ROUNDING = 8;

/** The SVG path along a line, its corners rounded. */
export function pathOf(line: Line): string {
	const at = ({ x, y }: Point) => `${String(x)},${String(y)}`;
	const toward = (from: Point, to: Point, by: number): Point => {
		const share = by / Math.hypot(to.x - from.x, to.y - from.y);
		return { x: from.x + (to.x - from.x) * share, y: from.y + (to.y - from.y) * share };
	};
	const turns = line.slice(1, -1).map((corner, i) => {
		const [before, after] = [line[i]!, line[i + 2]!];
		const room = [before, after].map((end) => Math.hypot(end.x - corner.x, end.y - corner.y) / 2);
		const by = Math.min(ROUNDING, ...room);
		return ` L${at(toward(corner, before, by))} Q${at(corner)} ${at(toward(corner, after, by))}`;
	});
	return `M${at(line[0]!)}${turns.join("")} L${at(line.at(-1)!)}`;
}

/** The shortest stretch with room for a mark beside its arrowhead. */
const MARKED = 32;

/** Where a line is marked, as text: on its last stretch, which only lines to the same box share, or its longest. */
export function markOf(line: Line): string {
	const stretches = line.slice(1).map((to, i) => {
		const from = line[i]!;
		return { x: (from.x + to.x) / 2, y: (from.y + to.y) / 2, length: Math.hypot(to.x - from.x, to.y - from.y) };
	});
	const last = stretches.at(-1)!;
	const { x, y } = last.length >= MARKED ? last : stretches.toSorted((a, b) => b.length - a.length)[0]!;
	return `${String(x)} ${String(y)}`;
}

/** The most a graph drawn `width` wide, and `height` tall when given, is scaled to show all of it. */
export function fitZoom(layout: Area, width: number, height = Number.POSITIVE_INFINITY): number {
	return Math.min(1, width / layout.width, height / layout.height);
}
