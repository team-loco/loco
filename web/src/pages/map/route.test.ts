import { expect, test } from "bun:test";

import { CARD_SIZE, lineKey, type Point } from "./geometry";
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

test("boxes that call each other have two lines apart", () => {
	const both = [
		{ from: "a", to: "b" },
		{ from: "b", to: "a" },
	];
	const [one, other] = [
		...routeLines(
			new Map([
				["a", { x: 0, y: 0 }],
				["b", { x: 400, y: 0 }],
			]),
			both,
		).values(),
	];
	expect(one![0]!.y).not.toBe(other![0]!.y);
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
