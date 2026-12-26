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
	ranksep: 28,
	nodesep: 18,
	edgesep: 14,
	margin: 14,
};

export interface Point {
	x: number;
	y: number;
}

/** A cubic Bézier: start, two controls, end. */
export type Curve = readonly [Point, Point, Point, Point];

export interface MapLayout {
	/** Each box's top left corner. */
	positions: ReadonlyMap<string, Point>;
	/** Each line, under `lineKey`. */
	lines: ReadonlyMap<string, readonly Curve[]>;
	width: number;
	height: number;
}

/** The key a line's curves are held under. */
export const lineKey = (from: string, to: string) => `${from}:${to}`;

/** The SVG path through a line's curves. */
export function pathOf(curves: readonly Curve[]): string {
	const at = ({ x, y }: Point) => `${String(x)},${String(y)}`;
	const [first] = curves;
	if (first === undefined) return "";
	return `M${at(first[0])}${curves.map(([, a, b, c]) => ` C${at(a)} ${at(b)} ${at(c)}`).join("")}`;
}

/** The most a graph drawn `width` wide, and `height` tall when given, is scaled to show all of it. */
export function fitZoom(layout: MapLayout, width: number, height = Number.POSITIVE_INFINITY): number {
	return Math.min(1, width / layout.width, height / layout.height);
}
