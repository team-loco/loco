import { describe, expect, test } from "bun:test";

import { align, arrange, drop, freePlace, hold, overlap, shrink } from "./arrange";
import { CARD_SIZE, PILL_SIZE, lineKey, type MapLayout, type MapSize, type Point } from "./geometry";
import { layoutMap } from "./layout";
import { crosses } from "./route";

const ids = ["web", "api", "auth", "worker", "postgres", "redis", "bucket", "mailer"];
const links = [
	["web", "api"],
	["web", "auth"],
	["api", "postgres"],
	["api", "redis"],
	["worker", "postgres"],
	["worker", "bucket"],
	["worker", "mailer"],
	["auth", "postgres"],
].map(([from, to]) => ({ from: from!, to: to! }));
const automatic = await layoutMap(
	ids.map((id) => ({ id, name: id, public: false })),
	links,
);

const overlapping = ({ positions }: MapLayout, { width, height }: MapSize) => {
	const boxes = [...positions];
	return boxes.flatMap(([id, a], i) =>
		boxes
			.slice(i + 1)
			.filter(([, b]) => Math.abs(a.x - b.x) < width && Math.abs(a.y - b.y) < height)
			.map(([other]) => `${id} ${other}`),
	);
};

const covered = ({ positions, lines, size }: MapLayout) =>
	links.flatMap(({ from, to }) =>
		[...positions]
			.filter(([id, at]) => id !== from && id !== to && crosses(lines.get(lineKey(from, to))!, at, size))
			.map(([id]) => `${from} ${to} behind ${id}`),
	);

test("a placed box stays where it was put, and the others keep their automatic places", () => {
	const layout = arrange(automatic, new Map([["postgres", { x: 40, y: -300 }]]), links);
	expect(layout.positions.get("postgres")).toEqual({ x: 40, y: -300 });
	for (const id of ids.filter((other) => other !== "postgres"))
		expect(layout.positions.get(id)).toEqual(automatic.positions.get(id));
	expect(layout.y).toBeLessThan(-300);
});

test("a box with no place makes way for one placed over it", () => {
	const taken = automatic.positions.get("api")!;
	const layout = arrange(automatic, new Map([["web", taken]]), links);
	expect(layout.positions.get("web")).toEqual(taken);
	expect(overlapping(layout, CARD_SIZE)).toEqual([]);
});

test("a place saved for a resource that isn't on the map is left out", () => {
	const layout = arrange(automatic, new Map([["gone", { x: 0, y: 0 }]]), links);
	expect(layout.positions).toEqual(new Map(automatic.positions));
});

const ARRANGED: Record<string, Record<string, Point>> = {
	"a target left of its caller": { postgres: { x: -400, y: 100 } },
	"a target above its caller": { postgres: { x: 330, y: -400 } },
	"a target below its caller": { redis: { x: 330, y: 1200 } },
	"a row": Object.fromEntries(ids.map((id, i) => [id, { x: i * 300, y: 0 }])),
	"a column": Object.fromEntries(ids.map((id, i) => [id, { x: 0, y: i * 160 }])),
	"a grid, backwards": Object.fromEntries(ids.map((id, i) => [id, { x: -(i % 3) * 320, y: Math.floor(i / 3) * 170 }])),
};

describe.each(Object.entries(ARRANGED))("%s", (_name, placed) => {
	test.each([
		["cards", CARD_SIZE],
		["pills", PILL_SIZE],
	])("%s: no box overlaps, no line passes behind another box, and all of it is in the area", (_size, size) => {
		const full = arrange(automatic, new Map(Object.entries(placed)), links);
		const layout = size === CARD_SIZE ? full : shrink(full, size);
		expect(overlapping(layout, size)).toEqual([]);
		expect(covered(layout)).toEqual([]);
		const points = [
			...[...layout.positions.values()].flatMap(({ x, y }) => [
				{ x, y },
				{ x: x + size.width, y: y + size.height },
			]),
			...[...layout.lines.values()].flat(),
		];
		for (const { x, y } of points) {
			expect(x).toBeGreaterThanOrEqual(layout.x);
			expect(y).toBeGreaterThanOrEqual(layout.y);
			expect(x).toBeLessThanOrEqual(layout.x + layout.width);
			expect(y).toBeLessThanOrEqual(layout.y + layout.height);
		}
	});
});

test("every line starts at its caller's edge and ends at its target's", () => {
	const { positions, lines } = arrange(automatic, new Map([["postgres", { x: 40, y: -300 }]]), links);
	const onEdge = ({ x, y }: Point, box: Point) => {
		const [dx, dy] = [x - box.x, y - box.y];
		const upright = (dx === 0 || dx === CARD_SIZE.width) && dy >= 0 && dy <= CARD_SIZE.height;
		const level = (dy === 0 || dy === CARD_SIZE.height) && dx >= 0 && dx <= CARD_SIZE.width;
		return upright || level;
	};
	for (const { from, to } of links) {
		const line = lines.get(lineKey(from, to))!;
		expect(onEdge(line[0]!, positions.get(from)!)).toBe(true);
		expect(onEdge(line.at(-1)!, positions.get(to)!)).toBe(true);
	}
});

test("a held box goes over the others without moving them, and only its own lines move", () => {
	const at = automatic.positions.get("api")!;
	const layout = hold(automatic, "web", at, links);
	expect(layout.positions).toEqual(new Map(automatic.positions).set("web", at));
	for (const { from, to } of links) {
		const key = lineKey(from, to);
		const line = expect(layout.lines.get(key)!);
		if (from === "web") line.not.toEqual(automatic.lines.get(key)!);
		else line.toEqual(automatic.lines.get(key)!);
	}
});

/** The lines that keep clear of the box `id` moved to `at`, and are not its own. */
const untouched = (id: string, at: Point) =>
	links.filter(({ from, to }) => {
		const line = automatic.lines.get(lineKey(from, to))!;
		return from !== id && to !== id && !crosses(line, at, CARD_SIZE);
	});

test("dropping a box leaves every other line as the layout drew it", () => {
	for (const id of ids) {
		const at = automatic.positions.get(id)!;
		const layout = drop(automatic, id, { x: at.x + 40, y: at.y + 700 }, links);
		for (const { from, to } of untouched(id, layout.positions.get(id)!))
			expect(layout.lines.get(lineKey(from, to))).toEqual(automatic.lines.get(lineKey(from, to)));
	}
});

test("a line goes around a box dropped on it", () => {
	const [start, end] = automatic.lines.get(lineKey("worker", "mailer"))!;
	const middle = {
		x: (start!.x + end!.x) / 2 - CARD_SIZE.width / 2,
		y: (start!.y + end!.y) / 2 - CARD_SIZE.height / 2,
	};
	const layout = drop(automatic, "web", middle, links);
	expect(covered(layout)).toEqual([]);
});

test("a map saved after a drag opens as it was left", () => {
	const dropped = drop(automatic, "api", { x: 900, y: 800 }, links);
	const reopened = arrange(automatic, dropped.positions, links);
	expect(reopened.lines).toEqual(dropped.lines);
});

test("a box put back where the layout had it takes the layout's lines back", () => {
	const dropped = drop(automatic, "api", { x: 900, y: 800 }, links);
	const back = drop(dropped, "api", automatic.positions.get("api")!, links);
	expect(back.lines).toEqual(new Map(automatic.lines));
});

test("a box dropped beside one at a fractional place lands on whole pixels, clear of it", () => {
	const at = { x: 889.2, y: 100.4 };
	const layout = {
		...automatic,
		positions: new Map([
			["web", { x: 0, y: 0 }],
			["api", at],
		]),
	};
	for (const [dx, dy] of [
		[150, 0],
		[-150, 0],
		[0, 50],
		[0, -50],
		[60.3, 40.7],
	] as const) {
		const place = drop(layout, "web", { x: at.x + dx, y: at.y + dy }, []).positions.get("web")!;
		expect([Number.isInteger(place.x), Number.isInteger(place.y)]).toEqual([true, true]);
		expect(overlap(place, at)).toBe(false);
	}
});

test("every place on an arranged map is in whole pixels", () => {
	const { positions } = arrange(automatic, new Map([["web", { x: 500, y: 90 }]]), links);
	for (const { x, y } of positions.values()) expect([x, y].every(Number.isInteger)).toBe(true);
});

test("a box dropped on others goes to the nearest free place", () => {
	const others = [
		{ x: 0, y: 0 },
		{ x: 0, y: 90 },
	];
	expect(freePlace({ x: 500, y: 0 }, others)).toEqual({ x: 500, y: 0 });
	const place = freePlace({ x: 10, y: 60 }, others);
	expect(others.some((other) => overlap(place, other))).toBe(false);
	expect(Math.hypot(place.x - 10, place.y - 60)).toBeLessThan(CARD_SIZE.width * 1.2);
});

test("a box lines up with one it is almost level with, in whole pixels the API accepts", () => {
	const others = [{ x: 100, y: 200 }];
	expect(align({ x: 104.4, y: 250.6 }, others)).toEqual({ x: 100, y: 251 });
	expect(align({ x: 1e9, y: -1e9 }, others)).toEqual({ x: 100_000, y: -100_000 });
});

test("a line to a resource the automatic layout doesn't hold yet waits for it", () => {
	const added = [...links, { from: "web", to: "new" }];
	const { lines } = arrange(automatic, new Map([["web", { x: 0, y: -300 }]]), added);
	expect(lines.has(lineKey("web", "new"))).toBe(false);
	expect(lines.size).toBe(links.length);
});
