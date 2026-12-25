/** Box size and the gaps between boxes; a column holds at most `rows` boxes. */
export interface Spacing {
	width: number;
	height: number;
	gapX: number;
	gapY: number;
	rows: number;
	/** How far apart the lanes of lines to neighbouring boxes sit. */
	lane: number;
}

export const CARD_SPACING: Spacing = { width: 180, height: 116, gapX: 70, gapY: 28, rows: 12, lane: 5 };
export const PILL_SPACING: Spacing = { width: 92, height: 36, gapX: 20, gapY: 24, rows: 6, lane: 2 };

/** Columns the grid of unconnected boxes has at least. */
const GRID_COLUMNS = 4;
const CORNER = 8;
/** Lanes between a line running right to left and one running left to right between the same boxes. */
const BACK_LANES = 1.6;

export interface Point {
	x: number;
	y: number;
}

export interface Layout {
	positions: ReadonlyMap<string, Point>;
	width: number;
	height: number;
}

interface Link {
	from: string;
	to: string;
}

/** Each linked box's depth, the longest chain of references into it, and its callers, with a cycle cut where it closes. */
function chains(ids: readonly string[], links: readonly Link[]) {
	const next = new Map<string, string[]>(ids.map((id) => [id, []]));
	for (const { from, to } of links) next.get(from)?.push(to);
	const open = new Set<string>();
	const done = new Set<string>();
	const callers = new Map<string, string[]>(ids.map((id) => [id, []]));
	const order: string[] = [];
	const visit = (id: string) => {
		open.add(id);
		for (const to of next.get(id) ?? []) {
			if (open.has(to)) continue;
			callers.get(to)?.push(id);
			if (!done.has(to)) visit(to);
		}
		open.delete(id);
		done.add(id);
		order.push(id);
	};
	for (const id of ids) if (!done.has(id)) visit(id);
	const depth = new Map<string, number>();
	for (const id of order.toReversed())
		depth.set(id, Math.max(0, ...(callers.get(id) ?? []).map((caller) => (depth.get(caller) ?? 0) + 1)));
	return { depth, callers };
}

/** Referring boxes sit left of what they read; boxes with no line fill a grid underneath. */
export function layoutGraph(ids: readonly string[], links: readonly Link[], spacing: Spacing): Layout {
	const { width, height, gapX, gapY, rows, lane } = spacing;
	let top = gapX / 2;
	const linked = new Set(links.flatMap(({ from, to }) => [from, to]));
	const connected = ids.filter((id) => linked.has(id));
	const { depth, callers } = chains(connected, links);
	const row = new Map<string, number>();
	const positions = new Map<string, Point>();
	const place = (id: string, column: number, line: number) => {
		row.set(id, line);
		positions.set(id, { x: gapX / 2 + column * (width + gapX), y: line * (height + gapY) });
	};
	// The mean row of the placed boxes that read this one, so lines stay short.
	const pull = (id: string) => {
		const at = (callers.get(id) ?? []).flatMap((caller) => row.get(caller) ?? []);
		return at.length === 0 ? 0 : at.reduce((a, b) => a + b, 0) / at.length;
	};
	let columns = 0;
	let tallest = 0;
	for (let level = 0; level <= Math.max(-1, ...depth.values()); level++) {
		const members = connected
			.filter((id) => depth.get(id) === level)
			.map((id) => ({ id, at: pull(id) }))
			.toSorted((a, b) => a.at - b.at);
		members.forEach(({ id }, i) => {
			place(id, columns + Math.floor(i / rows), i % rows);
		});
		columns += Math.ceil(members.length / rows);
		tallest = Math.max(tallest, Math.min(members.length, rows));
	}
	const loose = ids.filter((id) => !linked.has(id));
	const across = Math.max(columns, GRID_COLUMNS);
	loose.forEach((id, i) => {
		place(id, i % across, tallest + Math.floor(i / across));
	});
	// A line past a column into the first row runs above the boxes, as far from the edge as they are from the side.
	const over = links.some(({ from, to }) => {
		const [a, b] = [positions.get(from), positions.get(to)];
		return b?.y === 0 && a !== undefined && Math.abs(b.x - a.x) > width + gapX;
	});
	if (over) top += gapY / 2 + lane;
	for (const at of positions.values()) at.y += top;
	const used = Math.max(columns, Math.min(loose.length, across));
	const lines = tallest + Math.ceil(loose.length / across);
	return { positions, width: used * (width + gapX), height: top + lines * (height + gapY) };
}

/** The most a graph drawn `width` wide, and `height` tall when given, is scaled to show all of it. */
export function fitZoom(layout: Layout, width: number, height = Number.POSITIVE_INFINITY): number {
	return Math.min(1, width / layout.width, height / layout.height);
}

/** A line's corners between two boxes; a line past a column runs in the empty strip above its target's row. */
export function routeLine(from: Point, to: Point, { width, height, gapX, gapY, lane }: Spacing): Point[] {
	const columns = Math.round((to.x - from.x) / (width + gapX));
	const back = columns < 0 ? BACK_LANES * lane : 0;
	// Lines to neighbouring boxes turn and run in different lanes, so each can be followed to its box.
	const cell = Math.round(to.x / (width + gapX)) + 2 * Math.round(to.y / (height + gapY));
	const own = back + ((cell % 3) - 1) * lane;
	const y1 = from.y + height / 2 + back;
	const y2 = to.y + height / 2 + back;
	if (columns === 0) {
		const edge = from.x + width;
		const gutter = edge + gapX / 2 + own;
		return [
			{ x: edge, y: y1 },
			{ x: gutter, y: y1 },
			{ x: gutter, y: y2 },
			{ x: edge, y: y2 },
		];
	}
	const direction = Math.sign(columns);
	const x1 = direction > 0 ? from.x + width : from.x;
	const x2 = direction > 0 ? to.x : to.x + width;
	const near = x1 + (direction * gapX) / 2 + own;
	const start = [
		{ x: x1, y: y1 },
		{ x: near, y: y1 },
	];
	if (Math.abs(columns) === 1) return [...start, { x: near, y: y2 }, { x: x2, y: y2 }];
	const far = x2 - (direction * gapX) / 2 + own;
	const strip = to.y - gapY / 2 + own;
	return [...start, { x: near, y: strip }, { x: far, y: strip }, { x: far, y: y2 }, { x: x2, y: y2 }];
}

/** An SVG path through right-angled corners, each rounded. */
export function roundedPath(points: readonly Point[]): string {
	const [first, ...rest] = points;
	if (first === undefined) return "";
	let path = `M${String(first.x)},${String(first.y)}`;
	rest.forEach((corner, i) => {
		const after = rest[i + 1];
		if (after === undefined) {
			path += ` L${String(corner.x)},${String(corner.y)}`;
			return;
		}
		const before = points[i]!;
		const radius = (a: Point) => Math.min(CORNER, Math.hypot(a.x - corner.x, a.y - corner.y) / 2);
		const toward = (a: Point) => {
			const x = corner.x + Math.sign(a.x - corner.x) * radius(a);
			const y = corner.y + Math.sign(a.y - corner.y) * radius(a);
			return `${String(x)},${String(y)}`;
		};
		path += ` L${toward(before)} Q${String(corner.x)},${String(corner.y)} ${toward(after)}`;
	});
	return path;
}
