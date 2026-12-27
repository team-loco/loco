import { CARD_SIZE, lineKey, type Curve, type MapSize, type Point } from "./geometry";

export interface Link {
	from: string;
	to: string;
}

/** Room a box's side keeps free of line ends, split above and below. */
const PORT_PADDING = 14;
/** The height of an arrowhead; ends closer than this share one. */
const ARROW = 8;
/** The most room between two line ends on one side. */
const PORT_STEP = 16;
/** Room a line keeps from the boxes it passes. */
const CLEAR = 12;
/** Room between two lines passing the same boxes. */
const LANE = 8;
/** Room a line has beside a box to turn in. */
const TURN = 24;
/** What a line over a box, a turn, and a pixel sideways in a bend with little room cost, in pixels of its length. */
const [COVER_COST, TURN_COST, SQUASH_COST] = [10_000, 40, 2];
/** How much longer than a line down the map one across it may be. */
const DOWN_COST = 60;
/** The points tested along a curve, close enough that none steps over a box. */
const SAMPLES = 24;

const compare = (a: string, b: string) => Number(a > b) - Number(a < b);

/** A curve that leaves and arrives level. */
export function bend(from: Point, to: Point): Curve {
	const half = (to.x - from.x) / 2;
	return [from, { x: from.x + half, y: from.y }, { x: to.x - half, y: to.y }, to];
}

/** One end of a line on the side of a box. */
export interface End {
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
export function spread(ends: readonly End[], { height }: Pick<MapSize, "height">) {
	const sides = Map.groupBy(ends, (end) => `${String(end.side)}${end.id}`);
	for (const side of sides.values()) {
		const step = Math.min(height / 4, PORT_STEP, (height - PORT_PADDING) / Math.max(1, side.length - 1));
		side
			.toSorted((a, b) => a.toward - b.toward || compare(a.key, b.key))
			.forEach((end, i) => {
				if (end.arrow && step < ARROW) return;
				end.y += (i - (side.length - 1) / 2) * step;
			});
	}
}

/** A stretch a line runs level, past the boxes between `left` and `right`. */
interface Run {
	left: number;
	right: number;
	y: number;
}

/** The boxes and gaps lines are routed around, in a frame where lines run across. */
interface Field {
	/** Each box's top left corner. */
	at: ReadonlyMap<string, Point>;
	width: number;
	height: number;
	clear: number;
	turn: number;
	lane: number;
}

function draw(start: Point, runs: readonly Run[], end: Point): Curve[] {
	const rightwards = end.x >= start.x;
	const curves: Curve[] = [];
	let at = start;
	for (const { left, right, y } of runs) {
		const [enter, leave] = rightwards ? [left, right] : [right, left];
		curves.push(bend(at, { x: enter, y }), bend({ x: enter, y }, { x: leave, y }));
		at = { x: leave, y };
	}
	return [...curves, bend(at, end)];
}

function pointOn([a, b, c, d]: Curve, t: number): Point {
	const s = 1 - t;
	const mix = (p: number, q: number, r: number, u: number) =>
		s * s * s * p + 3 * s * s * t * q + 3 * s * t * t * r + t * t * t * u;
	return { x: mix(a.x, b.x, c.x, d.x), y: mix(a.y, b.y, c.y, d.y) };
}

/** Whether any of the curves runs over the box with this top left corner, or within `room` of it. */
export function crosses(
	curves: readonly Curve[],
	box: Point,
	{ width, height }: Pick<MapSize, "width" | "height">,
	room = 0,
): boolean {
	const across = (x: number) => x > box.x - room && x < box.x + width + room;
	const upright = (y: number) => y > box.y - room && y < box.y + height + room;
	return curves.some((curve) => {
		const [a, b, c, d] = curve;
		const beside = Math.max(a.x, b.x, c.x, d.x) <= box.x - room || Math.min(a.x, b.x, c.x, d.x) >= box.x + width + room;
		if (beside) return false;
		const above = Math.max(a.y, b.y, c.y, d.y) <= box.y - room || Math.min(a.y, b.y, c.y, d.y) >= box.y + height + room;
		if (above) return false;
		return Array.from({ length: SAMPLES + 1 }, (_, i) => i / SAMPLES).some((t) => {
			const { x, y } = pointOn(curve, t);
			return across(x) && upright(y);
		});
	});
}

/** The height nearest `aim` that clears every box and earlier line between left and right. */
function freeHeight(aim: number, left: number, right: number, field: Field, taken: readonly Run[]): number {
	const blocked = [
		...[...field.at.values()]
			.filter(({ x }) => x < right && x + field.width > left)
			.map(({ y }) => [y - field.clear, y + field.height + field.clear] as const),
		...taken
			.filter((run) => run.left < right && run.right > left)
			.map(({ y }) => [y - field.lane, y + field.lane] as const),
	];
	return [aim, ...blocked.flat()]
		.filter((y) => !blocked.some(([top, bottom]) => y > top && y < bottom))
		.reduce((best, y) => (Math.abs(y - aim) < Math.abs(best - aim) ? y : best), Infinity);
}

/** The level runs that take a line around the boxes in its way, in the order it reaches them. */
function runsAround(ends: readonly [string, string], start: Point, end: Point, field: Field, taken: readonly Run[]) {
	const others = [...field.at].filter(([id]) => !ends.includes(id)).map(([, at]) => at);
	const [first, last] = [Math.min(start.x, end.x) + field.turn, Math.max(start.x, end.x) - field.turn];
	const passed = new Set<Point>();
	let runs: Run[] = [];
	for (;;) {
		const curves = draw(start, runs, end);
		const met = others.filter((box) => !passed.has(box) && crosses(curves, box, field, field.clear / 3));
		if (met.length === 0 || first >= last) return runs;
		for (const box of met) passed.add(box);
		const stretches: { left: number; right: number }[] = [];
		for (const { x } of [...passed].toSorted((a, b) => a.x - b.x)) {
			const left = Math.min(last, Math.max(first, x - field.clear));
			const right = Math.max(first, Math.min(last, x + field.width + field.clear));
			const previous = stretches.at(-1);
			if (previous !== undefined && left - previous.right < 2 * field.turn) previous.right = right;
			else stretches.push({ left, right });
		}
		if (end.x < start.x) stretches.reverse();
		let from = start;
		runs = stretches.map(({ left, right }) => {
			const middle = (left + right) / 2;
			const aim = from.y + ((end.y - from.y) * (middle - from.x)) / (end.x - from.x);
			const y = freeHeight(aim, left, right, field, taken);
			from = { x: middle, y };
			return { left, right, y };
		});
	}
}

interface Route {
	key: string;
	start: End;
	end: End;
	startX: number;
	endX: number;
	around: (startY: number, endY: number, taken: readonly Run[]) => Run[];
	/** The line on its own, from the middle of one side to the middle of the other. */
	alone: Curve[];
}

/** The way from one box to another that leaves one side and arrives at the facing one. */
function plan({ from, to }: Link, field: Field): Route {
	const { at, width, height } = field;
	const [a, b] = [at.get(from)!, at.get(to)!];
	const side = b.x >= a.x ? 1 : -1;
	const [startX, endX] = side > 0 ? [a.x + width, b.x] : [a.x, b.x + width];
	const [startY, endY] = [a.y + height / 2, b.y + height / 2];
	const around = (y1: number, y2: number, taken: readonly Run[]) =>
		runsAround([from, to], { x: startX, y: y1 }, { x: endX, y: y2 }, field, taken);
	const runs = around(startY, endY, []);
	const key = lineKey(from, to);
	return {
		key,
		start: { key, id: from, side, toward: runs[0]?.y ?? endY, arrow: false, y: startY },
		end: { key, id: to, side: -side, toward: runs.at(-1)?.y ?? startY, arrow: true, y: endY },
		startX,
		endX,
		around,
		alone: draw({ x: startX, y: startY }, runs, { x: endX, y: endY }),
	};
}

/** How bad a line looks on its own; Infinity when its boxes leave no room between the two sides. */
function cost({ start, end, startX, endX, alone }: Route, field: Field): number {
	if ((endX - startX) * start.side <= 0) return Infinity;
	const others = [...field.at].filter(([id]) => id !== start.id && id !== end.id);
	const covered = others.filter(([, box]) => crosses(alone, box, field, field.clear / 3));
	const bends = alone.map(([a, , , d]) => {
		const [along, sideways] = [Math.abs(d.x - a.x), Math.abs(d.y - a.y)];
		return Math.hypot(along, sideways) + SQUASH_COST * Math.max(0, sideways - 2 * along);
	});
	return covered.length * COVER_COST + alone.length * TURN_COST + bends.reduce((sum, length) => sum + length, 0);
}

/** The lines of the routes, their ends spread along each box's side and their level runs apart. */
function routeAcross(routes: readonly Route[], field: Field): [string, readonly Curve[]][] {
	spread(
		routes.flatMap(({ start, end }) => [start, end]),
		field,
	);
	const taken: Run[] = [];
	return routes.map(({ key, start, end, startX, endX, around }) => {
		const runs = around(start.y, end.y, taken);
		taken.push(...runs);
		return [key, draw({ x: startX, y: start.y }, runs, { x: endX, y: end.y })];
	});
}

const flip = ({ x, y }: Point): Point => ({ x: y, y: x });

/** A line for each link between boxes at any places, around the boxes in its way. */
export function routeLines(
	at: ReadonlyMap<string, Point>,
	links: readonly Link[],
	size: MapSize,
): Map<string, readonly Curve[]> {
	const scale = size.nodesep / CARD_SIZE.nodesep;
	const room = { clear: CLEAR * scale, turn: TURN * scale, lane: LANE * scale };
	const level: Field = { at, width: size.width, height: size.height, ...room };
	const flipped = new Map([...at].map(([id, point]) => [id, flip(point)]));
	const upright: Field = { at: flipped, width: size.height, height: size.width, ...room };
	const across: Route[] = [];
	const down: Route[] = [];
	for (const link of links.toSorted((a, b) => compare(lineKey(a.from, a.to), lineKey(b.from, b.to)))) {
		const [beside, below] = [plan(link, level), plan(link, upright)];
		if (cost(beside, level) <= cost(below, upright) + DOWN_COST * scale) across.push(beside);
		else down.push(below);
	}
	return new Map([
		...routeAcross(across, level),
		...routeAcross(down, upright).map(
			([key, curves]) => [key, curves.map(([a, b, c, d]): Curve => [flip(a), flip(b), flip(c), flip(d)])] as const,
		),
	]);
}
