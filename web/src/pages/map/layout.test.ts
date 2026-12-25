import { describe, expect, test } from "bun:test";

import {
	CARD_SPACING,
	PILL_SPACING,
	fitZoom,
	layoutGraph,
	roundedPath,
	routeLine,
	type Point,
	type Spacing,
} from "./layout";

const link = (from: string, to: string) => ({ from, to });

/** The boxes a line's straight runs pass through, apart from the two it joins. */
function crossed(ids: string[], links: { from: string; to: string }[], spacing: Spacing) {
	const { positions } = layoutGraph(ids, links, spacing);
	const { width, height } = spacing;
	const inside = (a: Point, b: Point, box: Point) =>
		Math.max(a.x, b.x) > box.x &&
		Math.min(a.x, b.x) < box.x + width &&
		Math.max(a.y, b.y) > box.y &&
		Math.min(a.y, b.y) < box.y + height;
	return links.flatMap(({ from, to }) => {
		const points = routeLine(positions.get(from)!, positions.get(to)!, spacing);
		return ids.filter((id) => points.slice(1).some((point, i) => inside(points[i]!, point, positions.get(id)!)));
	});
}

/** Whether two straight runs lie on each other for part of their length. */
function overlap([a, b]: [Point, Point], [c, d]: [Point, Point]) {
	const shared = (p: number, q: number, r: number, s: number) =>
		Math.min(Math.max(p, q), Math.max(r, s)) > Math.max(Math.min(p, q), Math.min(r, s));
	if (a.y === b.y && c.y === d.y) return a.y === c.y && shared(a.x, b.x, c.x, d.x);
	if (a.x === b.x && c.x === d.x) return a.x === c.x && shared(a.y, b.y, c.y, d.y);
	return false;
}

const runs = (points: Point[]) => points.slice(1).map((point, i): [Point, Point] => [points[i]!, point]);

describe("routeLine", () => {
	test.each([
		["beside each other", ["a", "b"], [link("a", "b"), link("b", "a")]],
		["a column apart", ["a", "c", "b"], [link("a", "c"), link("c", "b"), link("a", "b"), link("b", "a")]],
	])("draws two resources that read each other apart when %s", (_, ids, links) => {
		const { positions } = layoutGraph(ids, links, CARD_SPACING);
		const there = runs(routeLine(positions.get("a")!, positions.get("b")!, CARD_SPACING));
		const back = runs(routeLine(positions.get("b")!, positions.get("a")!, CARD_SPACING));
		expect(there.some((run) => back.some((other) => overlap(run, other)))).toBe(false);
	});
});

test("lines into neighbouring boxes turn in different lanes", () => {
	const { positions } = layoutGraph(["a", "b", "c"], [link("a", "b"), link("a", "c")], CARD_SPACING);
	const turn = (to: string) => routeLine(positions.get("a")!, positions.get(to)!, CARD_SPACING)[1]!.x;
	expect(turn("b")).not.toBe(turn("c"));
});

test("fitZoom shrinks a graph to the room it has and never enlarges it", () => {
	const layout = { positions: new Map<string, Point>(), width: 1000, height: 400 };
	expect(fitZoom(layout, 500)).toBe(0.5);
	expect(fitZoom(layout, 1000, 100)).toBe(0.25);
	expect(fitZoom(layout, 2000)).toBe(1);
});

describe("layoutGraph", () => {
	test("puts a caller left of what it reads", () => {
		const { positions } = layoutGraph(["db", "api", "web"], [link("web", "api"), link("api", "db")], CARD_SPACING);
		expect(positions.get("web")!.x).toBeLessThan(positions.get("api")!.x);
		expect(positions.get("api")!.x).toBeLessThan(positions.get("db")!.x);
	});

	test("gives every box its own place inside the canvas", () => {
		const ids = Array.from({ length: 500 }, (_, i) => `r${String(i)}`);
		const links = ids.slice(1, 300).map((id) => link(id, "r0"));
		const { positions, width, height } = layoutGraph(ids, links, CARD_SPACING);
		const places = [...positions.values()];
		expect(new Set(places.map((p) => `${String(p.x)},${String(p.y)}`)).size).toBe(500);
		expect(places.every((p) => p.x + CARD_SPACING.width <= width && p.y + CARD_SPACING.height <= height)).toBe(true);
	});

	test.each([
		["cards", CARD_SPACING],
		["pills", PILL_SPACING],
	])("runs no line through a box of %s", (_, spacing) => {
		const ids = ["web", "worker", "api", "auth", "db"];
		const links = [
			link("web", "api"),
			link("api", "auth"),
			link("auth", "db"),
			link("web", "db"),
			link("worker", "db"),
			link("db", "web"),
			link("db", "worker"),
			link("auth", "web"),
		];
		expect(crossed(ids, links, spacing)).toEqual([]);
	});
});

test.each([
	["cards", CARD_SPACING],
	["pills", PILL_SPACING],
])("keeps a right-to-left line between %s clear of the row below it", (_, spacing) => {
	for (let column = 0; column < 3; column++)
		for (let row = 0; row < 3; row++) {
			const at = { x: column * (spacing.width + spacing.gapX), y: (row + 1) * (spacing.height + spacing.gapY) };
			const from = { x: at.x + 2 * (spacing.width + spacing.gapX), y: at.y };
			const strip = routeLine(from, at, spacing)[2]!.y;
			expect(at.y - strip).toBeGreaterThanOrEqual(6);
		}
});

test.each([
	["cards", CARD_SPACING],
	["pills", PILL_SPACING],
])("runs no line through a box of %s when a column wraps", (_, spacing) => {
	const many = Array.from({ length: spacing.rows + 2 }, (_item, i) => `t${String(i)}`);
	const links = [...many.map((id) => link("hub", id)), link(many.at(-1)!, "hub")];
	expect(crossed(["hub", ...many], links, spacing)).toEqual([]);
});

test("roundedPath turns a corner with a curve", () => {
	const path = roundedPath([
		{ x: 0, y: 0 },
		{ x: 40, y: 0 },
		{ x: 40, y: 40 },
	]);
	expect(path).toBe("M0,0 L32,0 Q40,0 40,8 L40,40");
});
