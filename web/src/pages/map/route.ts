import { CARD_SIZE, lineKey, type Line, type Point } from "./geometry";

export interface Link {
	from: string;
	to: string;
}

/** Room a line keeps from the boxes it passes, and the least it keeps where they are close together. */
const [ROOM, TIGHT] = [24, 12];
/** Room a line has beside a box to turn in. */
const TURN = 24;
/** What a line over a box, a corner, and a corner with no room to turn cost, in pixels of its length. */
const [COVER_COST, CORNER_COST, KINK_COST] = [10_000, 20, 600];
/** What a stretch with less than its full room beside a box costs. */
const TIGHT_COST = 40;
/** How much longer than a line down the map one across it may be. */
const DOWN_COST = 60;
/** How far off level two boxes can be and still have a straight line between them. */
const LEVEL = 8;
/** How far lines that run back, leftwards or upwards, stand from those that run the other way. */
const BACK = 10;
/** How far lines turn from each other, by how far down its column the caller stands. */
const LANES = [0, 8, -8, 16, -16];

export const compare = (a: string, b: string) => Number(a > b) - Number(a < b);

/** A stretch a line runs level, past the boxes between `left` and `right`. */
interface Run {
	left: number;
	right: number;
	y: number;
}

/** The boxes lines are routed around, in a frame where lines run across. */
interface Field {
	/** Each box's top left corner. */
	at: ReadonlyMap<string, Point>;
	width: number;
	height: number;
	/** The room a line back takes beside the line being routed, 0 without one. */
	beside: number;
}

/** The line without the corners it goes straight through. */
const straighten = (line: Line): Line => {
	const distinct = line.filter((at, i) => i === 0 || at.x !== line[i - 1]!.x || at.y !== line[i - 1]!.y);
	return distinct.filter((at, i) => {
		const [before, after] = [distinct[i - 1], distinct[i + 1]];
		if (before === undefined || after === undefined) return true;
		const upright = before.x === at.x && at.x === after.x;
		const level = before.y === at.y && at.y === after.y;
		return !upright && !level;
	});
};

/** The line along the runs, turning in the gaps between them. */
function draw(start: Point, runs: readonly Run[], end: Point, lane: number): Line {
	const line = [start];
	const turnTo = (x: number, y: number) => {
		const from = line.at(-1)!;
		const room = Math.max(0, Math.abs(x - from.x) / 2 - TIGHT);
		const middle = (from.x + x) / 2 + Math.max(-room, Math.min(room, lane));
		line.push({ x: middle, y: from.y }, { x: middle, y }, { x, y });
	};
	for (const { left, right, y } of runs) {
		const [enter, leave] = end.x >= start.x ? [left, right] : [right, left];
		turnTo(enter, y);
		line.push({ x: leave, y });
	}
	turnTo(end.x, end.y);
	return straighten(line);
}

/** Whether a line runs over the box with this top left corner, or within `room` of it. */
export function crosses(
	line: Line,
	box: Point,
	{ width, height }: { width: number; height: number },
	room = 0,
): boolean {
	return line.slice(1).some((b, i) => {
		const a = line[i]!;
		const across = Math.max(a.x, b.x) > box.x - room && Math.min(a.x, b.x) < box.x + width + room;
		const upright = Math.max(a.y, b.y) > box.y - room && Math.min(a.y, b.y) < box.y + height + room;
		return across && upright;
	});
}

/** 1 where a line climbs, -1 where it drops, and 0 along a level stretch. */
const climb = (from: Point, to: Point) => (from.x === to.x ? Math.sign(from.y - to.y) : 0);

/** The line back, below one that runs rightwards: right of where that one climbs, and left of where it drops. */
function backBeside(line: Line): Line {
	const beside = line.map((at, i) => {
		const upright = climb(line[i - 1] ?? at, at) || climb(at, line[i + 1] ?? at);
		return { x: at.x + upright * BACK, y: at.y + BACK };
	});
	return beside.toReversed();
}

/** The best height near `aim` that clears every box between left and right. */
function freeHeight(aim: number, left: number, right: number, field: Field): number {
	const boxes = [...field.at.values()].filter(({ x }) => x < right && x + field.width > left);
	const blocked = (room: number) => boxes.map(({ y }) => [y - room - field.beside, y + field.height + room] as const);
	const [roomy, tight] = [blocked(ROOM), blocked(TIGHT)];
	const free = (y: number, spans: typeof tight) => !spans.some(([top, bottom]) => y > top && y < bottom);
	const away = (y: number) => Math.abs(y - aim);
	const nearest = [aim, ...roomy.flat(), ...tight.flat()].toSorted((a, b) => away(a) - away(b) || a - b);
	const cramped = nearest.find((y) => free(y, tight))!;
	const open = nearest.find((y) => free(y, roomy))!;
	return away(open) <= away(cramped) + TIGHT_COST ? open : cramped;
}

/** The boxes a line between two others runs over or against. */
function boxesMet({ from, to }: Link, line: Line, field: Field): Point[] {
	const others = [...field.at].filter(([id]) => id !== from && id !== to).map(([, box]) => box);
	const drawn = field.beside > 0 ? [line, backBeside(line)] : [line];
	return others.filter((box) => drawn.some((each) => crosses(each, box, field, TIGHT / 3)));
}

/** The line from `start` to `end`, around the boxes in its way. */
function around(link: Link, start: Point, end: Point, field: Field, lane: number): Line {
	const [first, last] = [Math.min(start.x, end.x) + TURN, Math.max(start.x, end.x) - TURN];
	const clear = TIGHT + field.beside;
	const passed = new Set<Point>();
	let line = draw(start, [], end, lane);
	for (;;) {
		const met = boxesMet(link, line, field).filter((box) => !passed.has(box));
		if (met.length === 0 || first >= last) return line;
		for (const box of met) passed.add(box);
		const stretches: { left: number; right: number }[] = [];
		for (const { x } of [...passed].toSorted((a, b) => a.x - b.x)) {
			const left = Math.min(last, Math.max(first, x - clear));
			const right = Math.max(first, Math.min(last, x + field.width + clear));
			const previous = stretches.at(-1);
			if (previous !== undefined && left - previous.right < 2 * TURN) previous.right = right;
			else stretches.push({ left, right });
		}
		if (end.x < start.x) stretches.reverse();
		let from = start;
		const runs = stretches.map(({ left, right }) => {
			const middle = (left + right) / 2;
			const aim = from.y + ((end.y - from.y) * (middle - from.x)) / (end.x - from.x);
			const y = freeHeight(aim, left, right, field);
			from = { x: middle, y };
			return { left, right, y };
		});
		line = draw(start, runs, end, lane);
	}
}

/** The lane of a caller at this height: callers of one column stand at least a box apart, so take different ones. */
function laneOf(y: number, height: number): number {
	const row = Math.round(y / (height + TIGHT));
	return LANES[((row % LANES.length) + LANES.length) % LANES.length]!;
}

/**
 * The line that leaves one side of a box for the facing side of another, and how bad it looks. Lines that run back have
 * places of their own on a side, so a box's calls and the calls to it stand apart. When the other box calls back, one
 * line runs beside the other.
 */
function plan(link: Link, field: Field) {
	const { at, width, height, beside } = field;
	const [a, b] = [at.get(link.from)!, at.get(link.to)!];
	const back = b.x < a.x;
	if (back && beside > 0) {
		const there: { line: Line; cost: number } = plan({ from: link.to, to: link.from }, field);
		return { ...there, line: backBeside(there.line) };
	}
	const port = back ? BACK : 0;
	const lane = laneOf(a.y, height);
	const [startX, endX] = back ? [a.x, b.x + width] : [a.x + width, b.x];
	const [startY, endY] = [a.y + height / 2 + port, b.y + height / 2 + port];
	const start = { x: startX, y: startY };
	const line = around(link, start, { x: endX, y: Math.abs(endY - startY) <= LEVEL ? startY : endY }, field, lane);
	// The two boxes leave no room between their sides.
	if ((endX - startX) * (back ? -1 : 1) <= 0) return { line, cost: Number.POSITIVE_INFINITY };
	const lengths = line.slice(1).map((to, i) => Math.abs(to.x - line[i]!.x) + Math.abs(to.y - line[i]!.y));
	const kinked = line.length > 2 && Math.min(lengths[0]!, lengths.at(-1)!) <= TIGHT;
	const cost =
		boxesMet(link, line, field).length * COVER_COST +
		(line.length - 2) * CORNER_COST +
		(kinked ? KINK_COST : 0) +
		lengths.reduce((sum, length) => sum + length, 0);
	return { line, cost };
}

const flip = ({ x, y }: Point): Point => ({ x: y, y: x });

/**
 * A line for each of `links` between full-size boxes at any places. A line depends on where its own two boxes are, on
 * whether they call each other, and on the boxes in its way: no line moves another, and no ID is read. `drawn` is every
 * line on the map.
 */
export function routeLines(
	at: ReadonlyMap<string, Point>,
	links: readonly Link[],
	drawn: readonly Link[] = links,
): Map<string, Line> {
	const { width, height } = CARD_SIZE;
	const level = { at, width, height };
	const upright = {
		at: new Map([...at].map(([id, point]) => [id, flip(point)])),
		width: height,
		height: width,
	};
	const keys = new Set(drawn.map(({ from, to }) => lineKey(from, to)));
	return new Map(
		links.map((link) => {
			const { from, to } = link;
			const beside = keys.has(lineKey(to, from)) ? BACK : 0;
			const [across, down] = [level, upright].map((field) => plan(link, { ...field, beside }));
			const line = across!.cost <= down!.cost + DOWN_COST ? across!.line : down!.line.map(flip);
			return [lineKey(from, to), line];
		}),
	);
}
