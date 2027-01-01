/** Box size, and the margin around the map. */
export interface MapSize {
	width: number;
	height: number;
	margin: number;
}

export const CARD_SIZE: MapSize = {
	width: 190,
	height: 64,
	margin: 44,
};
export const PILL_SIZE: MapSize = {
	width: 128,
	height: 38,
	margin: 14,
};

/** Between full-size boxes: from the Internet's column to the next, and down a column or along a row. */
export const COLUMN_GAP = 90;
export const ROW_GAP = 36;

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

/** Where the layout put full-size boxes, and the lines it drew between them. */
export interface Drawing {
	positions: ReadonlyMap<string, Point>;
	/** Each line, under `lineKey`. */
	lines: ReadonlyMap<string, Line>;
}

/** Everything drawn, and the area that holds it. */
export interface MapLayout extends Area {
	/** Each box's top left corner. */
	positions: ReadonlyMap<string, Point>;
	/** Each line, under `lineKey`. */
	lines: ReadonlyMap<string, Line>;
	size: MapSize;
	drawing: Drawing;
}

/** The smallest area that holds both. */
export function join(a: Area, b: Area): Area {
	const [x, y] = [Math.min(a.x, b.x), Math.min(a.y, b.y)];
	const [right, bottom] = [Math.max(a.x + a.width, b.x + b.width), Math.max(a.y + a.height, b.y + b.height)];
	return { x, y, width: right - x, height: bottom - y };
}

/** The key a line is held under. */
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

/** The least a mark keeps from the end of its line, clear of the arrowhead. */
const MARKED = 20;

/** Where a line is marked, as text: halfway along its last stretch, or back past the corner when that is short. */
export function markOf(line: Line): string {
	let to = line.at(-1)!;
	// A straight line has no corner to go back past.
	let left = line.length > 2 ? MARKED : 0;
	for (const from of line.slice(0, -1).toReversed()) {
		const length = Math.hypot(to.x - from.x, to.y - from.y);
		const along = to === line.at(-1) ? Math.max(left, length / 2) : left;
		if (along <= length) {
			const share = along / length;
			return `${String(to.x + (from.x - to.x) * share)} ${String(to.y + (from.y - to.y) * share)}`;
		}
		left -= length;
		to = from;
	}
	return `${String(to.x)} ${String(to.y)}`;
}

/** The most a graph drawn `width` wide, and `height` tall when given, is scaled to show all of it. */
export function fitZoom(layout: Area, width: number, height = Number.POSITIVE_INFINITY): number {
	return Math.min(1, width / layout.width, height / layout.height);
}
