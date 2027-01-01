import { samePlace } from "./boxes";
import { CARD_SIZE, lineKey, type Drawing, type Line, type MapLayout, type MapSize, type Point } from "./geometry";
import { crosses, routeLines, type Link } from "./route";

/** Room between a box and the ones around it, wherever it is dropped. */
const GAP = 12;
/** How far off a box can be and still line up with another. */
const SNAP = 8;
/** The farthest from the origin the API saves a box. */
const FARTHEST = 100_000;
const [STEP_X, STEP_Y] = [CARD_SIZE.width + GAP, CARD_SIZE.height + GAP];

/** Whether full-size boxes at these places overlap or nearly touch. */
export const overlap = (a: Point, b: Point) => Math.abs(a.x - b.x) < STEP_X && Math.abs(a.y - b.y) < STEP_Y;

const whole = ({ x, y }: Point): Point => ({ x: Math.round(x), y: Math.round(y) });

/** The place nearest to `target`, in whole pixels, where a full-size box overlaps none of the taken places. */
export function freePlace(target: Point, taken: readonly Point[]): Point {
	const at = whole(target);
	let near = taken.filter((other) => overlap(at, other));
	for (;;) {
		const xs = [at.x, ...near.flatMap(({ x }) => [Math.floor(x - STEP_X), Math.ceil(x + STEP_X)])];
		const ys = [at.y, ...near.flatMap(({ y }) => [Math.floor(y - STEP_Y), Math.ceil(y + STEP_Y)])];
		const places = xs.flatMap((x) => ys.map((y) => ({ x, y })));
		const free = places
			.filter((place) => !taken.some((other) => overlap(place, other)))
			.toSorted((a, b) => Math.hypot(a.x - at.x, a.y - at.y) - Math.hypot(b.x - at.x, b.y - at.y))[0];
		if (free !== undefined) return free;
		near = taken.filter((other) => places.some((place) => overlap(place, other)));
	}
}

/** The place in whole pixels, lined up with a box it is almost level with. */
export function align(at: Point, others: readonly Point[]): Point {
	const snap = (axis: "x" | "y") => {
		const off = (other: Point) => Math.abs(other[axis] - at[axis]);
		const nearest = others.toSorted((a, b) => off(a) - off(b))[0];
		const lined = nearest !== undefined && off(nearest) <= SNAP ? nearest : at;
		return Math.max(-FARTHEST, Math.min(FARTHEST, Math.round(lined[axis])));
	};
	return { x: snap("x"), y: snap("y") };
}

/** Every box at its placed position, else its automatic one, or beside it when a placed box is there. */
export function settle(automatic: ReadonlyMap<string, Point>, placed: ReadonlyMap<string, Point>): Map<string, Point> {
	const positions = new Map([...placed].filter(([id]) => automatic.has(id)));
	const fixed = [...positions.values()];
	const rest = [...automatic].filter(([id]) => !positions.has(id));
	const blocked = (at: Point) => fixed.some((other) => overlap(at, other));
	for (const [id, at] of rest) if (!blocked(at)) positions.set(id, at);
	for (const [id, at] of rest) if (blocked(at)) positions.set(id, freePlace(at, [...positions.values()]));
	return positions;
}

/** The map as the layout drew it. */
export function laidOut(positions: Drawing["positions"], lines: Drawing["lines"]): MapLayout {
	return enclose(positions, lines, CARD_SIZE, { positions, lines });
}

/** The map with boxes people placed. */
export function arrange(automatic: MapLayout, placed: ReadonlyMap<string, Point>, links: readonly Link[]): MapLayout {
	return draw(settle(automatic.positions, placed), links, automatic.drawing);
}

/** The map with a box held at a place over the others. Only its own lines are routed again. */
export function hold(layout: MapLayout, id: string, at: Point, links: readonly Link[]): MapLayout {
	const positions = new Map(layout.positions).set(id, at);
	const own = links.filter(({ from, to }) => from === id || to === id);
	const lines = new Map([...layout.lines, ...linesBetween(positions, own, layout.drawing)]);
	return enclose(positions, lines, CARD_SIZE, layout.drawing);
}

/** The map with a box dropped at the free place nearest to a point. */
export function drop(layout: MapLayout, id: string, at: Point, links: readonly Link[]): MapLayout {
	const others = [...layout.positions].filter(([other]) => other !== id).map(([, place]) => place);
	return draw(new Map(layout.positions).set(id, freePlace(at, others)), links, layout.drawing);
}

/** The boxes of a map with lines for `links` alone. */
export function relink({ positions, size, drawing }: MapLayout, links: readonly Link[]): MapLayout {
	// Lines are routed between full-size boxes, so smaller ones are grown for it and shrunk back.
	const [scaleX, scaleY] = [CARD_SIZE.width / size.width, CARD_SIZE.height / size.height];
	const grown = new Map([...positions].map(([id, { x, y }]) => [id, whole({ x: x * scaleX, y: y * scaleY })]));
	return shrink(draw(grown, links, drawing), size);
}

/** The map with one more box, its lines as they are. */
export function withBox({ positions, lines, size, drawing }: MapLayout, id: string, at: Point): MapLayout {
	return enclose(new Map(positions).set(id, at), lines, size, drawing);
}

/** A full-size map with smaller boxes. Distances shrink with the box, and boxes that are apart stay apart. */
export function shrink({ positions, lines, drawing }: MapLayout, size: MapSize): MapLayout {
	const [scaleX, scaleY] = [size.width / CARD_SIZE.width, size.height / CARD_SIZE.height];
	const scale = ({ x, y }: Point): Point => ({ x: x * scaleX, y: y * scaleY });
	return enclose(
		new Map([...positions].map(([id, at]) => [id, scale(at)])),
		new Map([...lines].map(([key, line]) => [key, line.map(scale)])),
		size,
		drawing,
	);
}

/** The map without a box, its lines as they are. */
export function withoutBox({ positions, lines, size, drawing }: MapLayout, id: string): MapLayout {
	return enclose(new Map([...positions].filter(([other]) => other !== id)), lines, size, drawing);
}

const draw = (positions: ReadonlyMap<string, Point>, links: readonly Link[], drawing: Drawing) =>
	enclose(positions, linesBetween(positions, links, drawing), CARD_SIZE, drawing);

/** Whether a line the layout drew still serves: both its boxes are where it put them, and no box stands on it. */
function stands(positions: ReadonlyMap<string, Point>, { from, to }: Link, line: Line, drawing: Drawing): boolean {
	const moved = [from, to].some((id) => !samePlace(positions.get(id), drawing.positions.get(id)));
	const others = [...positions].filter(([id]) => id !== from && id !== to);
	return !moved && !others.some(([, at]) => crosses(line, at, CARD_SIZE));
}

/**
 * The lines whose two resources have a place: one added since the automatic layout was worked out has none yet.
 * A line is the layout's own where that still serves, and routed around the boxes otherwise.
 */
function linesBetween(positions: ReadonlyMap<string, Point>, links: readonly Link[], drawing: Drawing) {
	const placed = links.filter(({ from, to }) => positions.has(from) && positions.has(to));
	const kept = new Map(
		placed.flatMap((link) => {
			const key = lineKey(link.from, link.to);
			const line = drawing.lines.get(key);
			return line !== undefined && stands(positions, link, line, drawing) ? [[key, line] as const] : [];
		}),
	);
	const rest = placed.filter(({ from, to }) => !kept.has(lineKey(from, to)));
	const routed = routeLines(positions, rest, placed);
	return new Map(
		placed.map(({ from, to }) => {
			const key = lineKey(from, to);
			return [key, kept.get(key) ?? routed.get(key)!];
		}),
	);
}

/** The boxes and lines with the area that holds them. */
function enclose(
	positions: MapLayout["positions"],
	lines: MapLayout["lines"],
	size: MapSize,
	drawing: Drawing,
): MapLayout {
	const points = [
		...[...positions.values()].flatMap(({ x, y }) => [
			{ x, y },
			{ x: x + size.width, y: y + size.height },
		]),
		...[...lines.values()].flat(),
	];
	const [left, top] = [Math.min(...points.map(({ x }) => x)), Math.min(...points.map(({ y }) => y))];
	const [right, bottom] = [Math.max(...points.map(({ x }) => x)), Math.max(...points.map(({ y }) => y))];
	return {
		positions,
		lines,
		size,
		drawing,
		x: left - size.margin,
		y: top - size.margin,
		width: right - left + 2 * size.margin,
		height: bottom - top + 2 * size.margin,
	};
}
