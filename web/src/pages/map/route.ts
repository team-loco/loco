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
/** Room a line keeps from the boxes it passes, and the least it keeps where they are close together. */
const [ROOM, TIGHT] = [24, 12];
/** Room between two lines passing the same boxes. */
const LANE = 16;
/** Room a line has beside a box to turn in. */
const TURN = 24;
/** What a line over a box, a turn, and a pixel sideways in a bend with little room cost, in pixels of its length. */
const [COVER_COST, TURN_COST, SQUASH_COST] = [10_000, 40, 1];
/** What a bend with no room to turn costs, and a stretch with less than its full room beside a box. */
const [KINK_COST, TIGHT_COST] = [600, 40];
/** How much longer than a line down the map one across it may be. */
const DOWN_COST = 60;
/** The points tested along a curve, close enough that none steps over a box. */
const SAMPLES = 24;

export const compare = (a: string, b: string) => Number(a > b) - Number(a < b);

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

/** The point a share `t` of the way along a curve. */
export function pointOn([a, b, c, d]: Curve, t: number): Point {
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

/** The best height near `aim` that clears every box and earlier line between left and right. */
function freeHeight(aim: number, left: number, right: number, field: Field, taken: readonly Run[]): number {
	const boxes = [...field.at.values()].filter(({ x }) => x < right && x + field.width > left);
	const runs = taken.filter((run) => run.left < right && run.right > left);
	const blocked = (room: number) => [
		...boxes.map(({ y }) => [y - room, y + field.height + room] as const),
		...runs.map(({ y }) => [y - LANE, y + LANE] as const),
	];
	const [roomy, tight] = [blocked(ROOM), blocked(TIGHT)];
	const free = (y: number, spans: typeof tight) => !spans.some(([top, bottom]) => y > top && y < bottom);
	const away = (y: number) => Math.abs(y - aim);
	const nearest = [aim, ...roomy.flat(), ...tight.flat()].toSorted((a, b) => away(a) - away(b));
	const cramped = nearest.find((y) => free(y, tight))!;
	const open = nearest.find((y) => free(y, roomy))!;
	return away(open) <= away(cramped) + TIGHT_COST ? open : cramped;
}

/** The boxes a line between two others runs over or against. */
const boxesMet = (ends: readonly [string, string], curves: readonly Curve[], field: Field) =>
	[...field.at]
		.filter(([id, box]) => !ends.includes(id) && crosses(curves, box, field, TIGHT / 3))
		.map(([, box]) => box);

/** The level runs that take a line around the boxes in its way, in the order it reaches them. */
function runsAround(ends: readonly [string, string], start: Point, end: Point, field: Field, taken: readonly Run[]) {
	const [first, last] = [Math.min(start.x, end.x) + TURN, Math.max(start.x, end.x) - TURN];
	const passed = new Set<Point>();
	let runs: Run[] = [];
	for (;;) {
		const met = boxesMet(ends, draw(start, runs, end), field).filter((box) => !passed.has(box));
		if (met.length === 0 || first >= last) return runs;
		for (const box of met) passed.add(box);
		const stretches: { left: number; right: number }[] = [];
		for (const { x } of [...passed].toSorted((a, b) => a.x - b.x)) {
			const left = Math.min(last, Math.max(first, x - TIGHT));
			const right = Math.max(first, Math.min(last, x + field.width + TIGHT));
			const previous = stretches.at(-1);
			if (previous !== undefined && left - previous.right < 2 * TURN) previous.right = right;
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
	const runs = runsAround([from, to], { x: startX, y: startY }, { x: endX, y: endY }, field, []);
	const key = lineKey(from, to);
	return {
		key,
		start: { key, id: from, side, toward: endY, arrow: false, y: startY },
		end: { key, id: to, side: -side, toward: startY, arrow: true, y: endY },
		startX,
		endX,
		alone: draw({ x: startX, y: startY }, runs, { x: endX, y: endY }),
	};
}

/** How bad a line looks on its own; Infinity when its boxes leave no room between the two sides. */
function cost({ start, end, startX, endX, alone }: Route, field: Field): number {
	if ((endX - startX) * start.side <= 0) return Infinity;
	const covered = boxesMet([start.id, end.id], alone, field);
	const bends = alone.map(([a, , , d]) => {
		const [along, sideways] = [Math.abs(d.x - a.x), Math.abs(d.y - a.y)];
		const kinked = along < 2 * TURN && sideways > along;
		return Math.hypot(along, sideways) + SQUASH_COST * Math.max(0, sideways - 2 * along) + (kinked ? KINK_COST : 0);
	});
	return covered.length * COVER_COST + alone.length * TURN_COST + bends.reduce((sum, length) => sum + length, 0);
}

/**
 * The lines of the routes, their level runs apart. The straightest lines choose theirs first. The ends stand along
 * each box's side in the order of where the lines go first, and a line that meets a box from there is routed again.
 */
function routeAcross(routes: readonly Route[], field: Field): [string, readonly Curve[]][] {
	const taken = new Map<Route, readonly Run[]>();
	const around = (route: Route) => {
		const { start, end, startX, endX } = route;
		const others = [...taken].flatMap(([other, runs]) => (other === route ? [] : runs));
		const runs = runsAround([start.id, end.id], { x: startX, y: start.y }, { x: endX, y: end.y }, field, others);
		taken.set(route, runs);
	};
	const line = ({ start, end, startX, endX }: Route, runs: readonly Run[]) =>
		draw({ x: startX, y: start.y }, runs, { x: endX, y: end.y });

	const climb = ({ start, end }: Route) => Math.abs(end.y - start.y);
	for (const route of routes.toSorted((a, b) => climb(a) - climb(b) || compare(a.key, b.key))) around(route);
	for (const [{ start, end }, runs] of taken) {
		start.toward = runs[0]?.y ?? end.y;
		end.toward = runs.at(-1)?.y ?? start.y;
	}
	spread(
		routes.flatMap(({ start, end }) => [start, end]),
		field,
	);
	for (const [route, runs] of taken) {
		if (boxesMet([route.start.id, route.end.id], line(route, runs), field).length > 0) around(route);
	}
	return [...taken].map(([route, runs]) => [route.key, line(route, runs)]);
}

const flip = ({ x, y }: Point): Point => ({ x: y, y: x });

/** A line for each link between full-size boxes at any places, around the boxes in its way. */
export function routeLines(at: ReadonlyMap<string, Point>, links: readonly Link[]): Map<string, readonly Curve[]> {
	const { width, height } = CARD_SIZE;
	const level: Field = { at, width, height };
	const upright: Field = {
		at: new Map([...at].map(([id, point]) => [id, flip(point)])),
		width: height,
		height: width,
	};
	const across: Route[] = [];
	const down: Route[] = [];
	for (const link of links.toSorted((a, b) => compare(lineKey(a.from, a.to), lineKey(b.from, b.to)))) {
		const [beside, below] = [plan(link, level), plan(link, upright)];
		if (cost(beside, level) <= cost(below, upright) + DOWN_COST) across.push(beside);
		else down.push(below);
	}
	return new Map([
		...routeAcross(across, level),
		...routeAcross(down, upright).map(
			([key, curves]) => [key, curves.map(([a, b, c, d]): Curve => [flip(a), flip(b), flip(c), flip(d)])] as const,
		),
	]);
}

/** A curve for each link from one box's side to the facing one, over whatever lies between. */
export function plainLines(at: ReadonlyMap<string, Point>, links: readonly Link[]): Map<string, readonly Curve[]> {
	const { width, height } = CARD_SIZE;
	return new Map(
		links.map(({ from, to }) => {
			const [a, b] = [at.get(from)!, at.get(to)!];
			const rightwards = b.x >= a.x;
			const start = { x: a.x + (rightwards ? width : 0), y: a.y + height / 2 };
			const end = { x: b.x + (rightwards ? 0 : width), y: b.y + height / 2 };
			return [lineKey(from, to), [bend(start, end)]];
		}),
	);
}
