import { expect, test } from "bun:test";

import { CARD_SIZE, lineKey, markOf, type Line, type Point } from "./geometry";
import { crosses, routeLines } from "./route";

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

test("every stretch is level or upright", () => {
	for (const line of lines.values())
		for (const [i, to] of line.slice(1).entries()) expect(line[i]!.x === to.x || line[i]!.y === to.y).toBe(true);
});

test("moving a box that is in no line's way changes only its own lines", () => {
	const moved = routeLines(new Map(at).set("mailer", { x: 1500, y: -300 }), links);
	const others = links.filter(({ to }) => to !== "mailer");
	for (const { from, to } of others) expect(moved.get(lineKey(from, to))).toEqual(lineOf({ from, to }));
	expect(moved.get("worker:mailer")).not.toEqual(lineOf({ from: "worker", to: "mailer" }));
});

test("a line between other boxes moves no line, whatever its caller is named", () => {
	const more = routeLines(new Map(at).set("aaa", { x: 2000, y: 2000 }).set("zzz", { x: 2400, y: 2000 }), [
		...links,
		{ from: "aaa", to: "zzz" },
	]);
	for (const link of links) expect(more.get(lineKey(link.from, link.to))).toEqual(lineOf(link));
});

test("the line between two boxes that are nearly level is straight", () => {
	const pair = [{ from: "a", to: "b" }];
	const between = (b: Point) =>
		routeLines(
			new Map([
				["a", { x: 0, y: 0 }],
				["b", b],
			]),
			pair,
		).get("a:b")!;
	expect(between({ x: 400, y: 6 })).toHaveLength(2);
	expect(between({ x: 6, y: 300 })).toHaveLength(2);
	expect(between({ x: 400, y: 80 })).toHaveLength(4);
});

test("a line keeps its distance from a box it passes", () => {
	const places = new Map([
		["a", { x: 0, y: 100 }],
		["b", { x: 600, y: 100 }],
		// The straight line from a to b would run 5px under this one.
		["c", { x: 300, y: 63 }],
	]);
	const line = routeLines(places, [{ from: "a", to: "b" }]).get("a:b")!;
	expect(crosses(line, places.get("c")!, CARD_SIZE, 11)).toBe(false);
});

/** The stretches of a line, as the areas they cover. */
const stretches = (line: Line) =>
	line.slice(1).map((to, i) => {
		const from = line[i]!;
		const [left, right] = [Math.min(from.x, to.x), Math.max(from.x, to.x)];
		return { left, right, top: Math.min(from.y, to.y), bottom: Math.max(from.y, to.y) };
	});

const touch = (one: Line, other: Line) =>
	stretches(one).some((a) =>
		stretches(other).some((b) => {
			const across = a.left <= b.right && b.left <= a.right;
			return across && a.top <= b.bottom && b.top <= a.bottom;
		}),
	);

test.each([
	{ x: 400, y: 0 },
	{ x: 400, y: 150 },
	{ x: 400, y: -150 },
	{ x: 100, y: 200 },
	{ x: -100, y: 200 },
	{ x: 0, y: 200 },
])("the lines of two boxes that call each other never meet, one at $x,$y from the other", (b) => {
	const both = [
		{ from: "a", to: "b" },
		{ from: "b", to: "a" },
	];
	const [one, other] = [
		...routeLines(
			new Map([
				["a", { x: 0, y: 0 }],
				["b", b],
			]),
			both,
		).values(),
	];
	expect(touch(one!, other!)).toBe(false);
});

test.each([-10, 0, 10, 20, 38])("the lines of a mutual pair stay apart around a box between them at height %i", (y) => {
	const both = [
		{ from: "a", to: "b" },
		{ from: "b", to: "a" },
	];
	const between = new Map([
		["a", { x: 0, y: 0 }],
		["x", { x: 280, y }],
		["b", { x: 560, y: 0 }],
	]);
	const [one, other] = [...routeLines(between, both).values()];
	expect(touch(one!, other!)).toBe(false);
	for (const line of [one!, other!]) expect(crosses(line, between.get("x")!, CARD_SIZE)).toBe(false);
});

test("a call to a box and a call from the same side of it stay apart", () => {
	const chained = routeLines(
		new Map([
			["a", { x: 0, y: 0 }],
			["m", { x: 400, y: 100 }],
			["z", { x: 0, y: 200 }],
		]),
		[
			{ from: "a", to: "m" },
			{ from: "m", to: "z" },
		],
	);
	expect(touch(chained.get("a:m")!, chained.get("m:z")!)).toBe(false);
});

test("a mark stands on the part of a line no line to another box shares", () => {
	expect(
		markOf([
			{ x: 0, y: 0 },
			{ x: 100, y: 0 },
		]),
	).toBe("50 0");
	expect(
		markOf([
			{ x: 0, y: 0 },
			{ x: 12, y: 0 },
		]),
	).toBe("6 0");
	const short = [
		{ x: 0, y: 0 },
		{ x: 90, y: 0 },
		{ x: 90, y: 100 },
		{ x: 102, y: 100 },
	];
	expect(markOf(short)).toBe("90 92");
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
	expect(lineOf({ from: "worker", to: "redis" }).at(-1)!.y).toBe(at.get("redis")!.y);
	expect(lineOf({ from: "search", to: "postgres" })[0]!.y).toBe(at.get("search")!.y + CARD_SIZE.height);
});
