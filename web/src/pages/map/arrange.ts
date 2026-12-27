import { CARD_SIZE, type MapLayout, type MapSize, type Point } from "./geometry";
import { routeLines, type Link } from "./route";

/** Room between a box and the ones around it, wherever it is dropped. */
const GAP = 12;
/** How far off a box can be and still line up with another. */
const SNAP = 6;
/** The farthest from the origin the API saves a box. */
const FARTHEST = 100_000;
const [STEP_X, STEP_Y] = [CARD_SIZE.width + GAP, CARD_SIZE.height + GAP];

/** Whether full-size boxes at these places overlap or nearly touch. */
export const overlap = (a: Point, b: Point) => Math.abs(a.x - b.x) < STEP_X && Math.abs(a.y - b.y) < STEP_Y;

/** The place nearest to `at` where a full-size box overlaps none of the taken places. */
export function freePlace(at: Point, taken: readonly Point[]): Point {
	let near = taken.filter((other) => overlap(at, other));
	for (;;) {
		const xs = [at.x, ...near.flatMap(({ x }) => [x - STEP_X, x + STEP_X])];
		const ys = [at.y, ...near.flatMap(({ y }) => [y - STEP_Y, y + STEP_Y])];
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
	const snap = (value: number, lines: readonly number[]) => {
		const line = lines.toSorted((a, b) => Math.abs(a - value) - Math.abs(b - value))[0];
		return Math.round(line !== undefined && Math.abs(line - value) <= SNAP ? line : value);
	};
	const limit = (value: number) => Math.max(-FARTHEST, Math.min(FARTHEST, value));
	return {
		x: limit(
			snap(
				at.x,
				others.map(({ x }) => x),
			),
		),
		y: limit(
			snap(
				at.y,
				others.map(({ y }) => y),
			),
		),
	};
}

/** Every box at its placed position, else its automatic one, or beside it when a placed box is there. */
function settle(automatic: ReadonlyMap<string, Point>, placed: ReadonlyMap<string, Point>): Map<string, Point> {
	const positions = new Map([...placed].filter(([id]) => automatic.has(id)));
	const fixed = [...positions.values()];
	const rest = [...automatic].filter(([id]) => !positions.has(id));
	const blocked = (at: Point) => fixed.some((other) => overlap(at, other));
	for (const [id, at] of rest) if (!blocked(at)) positions.set(id, at);
	for (const [id, at] of rest) if (blocked(at)) positions.set(id, freePlace(at, [...positions.values()]));
	return positions;
}

/**
 * The map with boxes people placed. `automatic` is laid out at full size, as places are, and the result is drawn at
 * `size`: distances shrink with the box, so boxes that are apart at full size stay apart.
 */
export function arrange(
	automatic: MapLayout,
	placed: ReadonlyMap<string, Point>,
	links: readonly Link[],
	size: MapSize,
): MapLayout {
	return draw(settle(automatic.positions, placed), links, size);
}

/** The map with a box at a place over the others, which stay where they are. */
export function hold(layout: MapLayout, id: string, at: Point, links: readonly Link[]): MapLayout {
	return draw(new Map(layout.positions).set(id, at), links, CARD_SIZE);
}

function draw(places: ReadonlyMap<string, Point>, links: readonly Link[], size: MapSize): MapLayout {
	const [scaleX, scaleY] = [size.width / CARD_SIZE.width, size.height / CARD_SIZE.height];
	const positions = new Map([...places].map(([id, { x, y }]) => [id, { x: x * scaleX, y: y * scaleY }]));
	// A resource added since the automatic layout was worked out has no place until the next one.
	const drawn = links.filter(({ from, to }) => positions.has(from) && positions.has(to));
	const lines = routeLines(positions, drawn, size);
	const points = [
		...[...positions.values()].flatMap(({ x, y }) => [
			{ x, y },
			{ x: x + size.width, y: y + size.height },
		]),
		...[...lines.values()].flat(2),
	];
	const [left, top] = [Math.min(...points.map(({ x }) => x)), Math.min(...points.map(({ y }) => y))];
	const [right, bottom] = [Math.max(...points.map(({ x }) => x)), Math.max(...points.map(({ y }) => y))];
	return {
		positions,
		lines,
		size,
		x: left - size.margin,
		y: top - size.margin,
		width: right - left + 2 * size.margin,
		height: bottom - top + 2 * size.margin,
	};
}
