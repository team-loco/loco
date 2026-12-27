import { expect, test } from "bun:test";

import { CARD_SIZE, lineKey, type Curve, type Point } from "./geometry";
import { crosses, pointOn, routeLines } from "./route";

const at = new Map<string, Point>(
	Object.entries({
		gateway: { x: 380, y: 0 },
		web: { x: 190, y: 150 },
		admin: { x: 570, y: 150 },
		auth: { x: 0, y: 320 },
		api: { x: 380, y: 320 },
		search: { x: 760, y: 320 },
		payments: { x: 570, y: 480 },
		worker: { x: 960, y: 480 },
		postgres: { x: 190, y: 660 },
		redis: { x: 570, y: 660 },
		assets: { x: 780, y: 660 },
		mailer: { x: 1160, y: 660 },
	}),
);
const links = Object.entries({
	gateway: ["web", "admin"],
	web: ["api", "auth", "search"],
	admin: ["api", "auth"],
	api: ["payments", "postgres", "redis", "assets"],
	worker: ["mailer", "postgres", "redis", "assets"],
	auth: ["postgres"],
	search: ["postgres"],
	payments: ["postgres"],
}).flatMap(([from, targets]) => targets.map((to) => ({ from, to })));
const lines = routeLines(at, links);
const lineOf = ({ from, to }: { from: string; to: string }) => lines.get(lineKey(from, to))!;

const trace = (curves: readonly Curve[]) =>
	curves.flatMap((curve) => Array.from({ length: 33 }, (_, i) => pointOn(curve, i / 32)));

const turn = (a: Point, b: Point, c: Point) => (b.x - a.x) * (c.y - a.y) - (b.y - a.y) * (c.x - a.x);

const meet = (one: readonly Point[], other: readonly Point[]) =>
	one.slice(1).some((b, i) =>
		other.slice(1).some((d, j) => {
			const [a, c] = [one[i]!, other[j]!];
			return turn(a, b, c) * turn(a, b, d) < 0 && turn(c, d, a) * turn(c, d, b) < 0;
		}),
	);

const level = (a: Point, b: Point) => a.x === b.x || a.y === b.y;

/** Whether two lines have an end on the same side of the same box. */
const shareSide = (one: (typeof links)[number], other: (typeof links)[number]) => {
	const [a, b] = [lineOf(one), lineOf(other)];
	const leave = one.from === other.from && level(a[0]![0], b[0]![0]);
	return leave || (one.to === other.to && level(a.at(-1)![3], b.at(-1)![3]));
};

test("lines on the same side of a box don't cross each other", () => {
	const crossed = links.flatMap((one, i) =>
		links
			.slice(i + 1)
			.filter((other) => shareSide(one, other))
			.filter((other) => meet(trace(lineOf(one)), trace(lineOf(other))))
			.map((other) => `${lineKey(one.from, one.to)} over ${lineKey(other.from, other.to)}`),
	);
	expect(crossed).toEqual([]);
});

test("every bend has room to turn", () => {
	const kinked = links.filter((link) =>
		lineOf(link).some(([a, b, , d]) => {
			const [across, down] = [Math.abs(d.x - a.x), Math.abs(d.y - a.y)];
			const [along, sideways] = a.y === b.y ? [across, down] : [down, across];
			return along < 48 && sideways > along;
		}),
	);
	expect(kinked).toEqual([]);
});

test("a line keeps its distance from the boxes it passes", () => {
	const close = links.flatMap(({ from, to }) =>
		[...at]
			.filter(([id, box]) => id !== from && id !== to && crosses(lineOf({ from, to }), box, CARD_SIZE, 20))
			.map(([id]) => `${lineKey(from, to)} by ${id}`),
	);
	expect(close).toEqual([]);
});

test("a line to a box below arrives from above where the gap beside it is narrow", () => {
	expect(lineOf({ from: "worker", to: "redis" }).at(-1)![3].y).toBe(at.get("redis")!.y);
	expect(lineOf({ from: "search", to: "postgres" })[0]![0].y).toBe(at.get("search")!.y + CARD_SIZE.height);
});
