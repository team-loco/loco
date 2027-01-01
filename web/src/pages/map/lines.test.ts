import { describe, expect, test } from "bun:test";

import { drop, overlap, shrink } from "./arrange";
import { INTERNET } from "./boxes";
import { CARD_SIZE, PILL_SIZE, lineKey, type MapSize, type Point } from "./geometry";
import { layoutMap } from "./layout";
import { arrangedMap, drawnMap } from "./lines";
import { crosses } from "./route";

// Seven boxes: a chain of references, and three with none, which stand in a grid.
const ids = ["a", "b", "c", "d", "x", "y", "z"];
const references = [
	{ from: "a", to: "b" },
	{ from: "b", to: "c" },
	{ from: "c", to: "d" },
];
const traffic = [
	{ from: "a", to: "d" },
	{ from: "x", to: "z" },
	{ from: "d", to: "y" },
	{ from: INTERNET, to: "c" },
	{ from: INTERNET, to: "z" },
];
const resting = await layoutMap(
	ids.map((id) => ({ id, name: id, public: false })),
	references,
);
const laidOut = (size: MapSize) => (size === CARD_SIZE ? resting : shrink(resting, size));
const drawn = ({
	size = CARD_SIZE,
	held,
	publicIds = ["c", "z"],
	kind = "traffic",
}: Partial<{
	size: MapSize;
	held: { id: string; at: Point };
	publicIds: string[];
	kind: "traffic" | "variables";
}> = {}) =>
	drawnMap({
		resting: arrangedMap(laidOut(size), new Map(), publicIds, references),
		held: held ?? null,
		references,
		traffic: publicIds.length > 0 ? traffic : traffic.filter(({ from }) => from !== INTERNET),
		kind,
	});

describe("drawnMap", () => {
	test("has every box at the same place for both kinds of line, the Internet left of them all", () => {
		const [called, variables] = [drawn(), drawn({ kind: "variables" })];
		for (const id of ids) {
			expect(called.positions.get(id)).toEqual(resting.positions.get(id));
			expect(variables.positions.get(id)).toEqual(resting.positions.get(id));
			expect(called.positions.get(INTERNET)!.x + CARD_SIZE.width).toBeLessThan(resting.positions.get(id)!.x);
		}
		expect(variables.positions.has(INTERNET)).toBe(false);
		expect(variables.x).toBeGreaterThan(called.x);
	});

	test("covers the same area for both kinds of line while no resource is public", () => {
		const area = ({ x, y, width, height }: ReturnType<typeof drawn>) => ({ x, y, width, height });
		expect(area(drawn({ publicIds: [] }))).toEqual(area(drawn({ publicIds: [], kind: "variables" })));
	});

	test.each([CARD_SIZE, PILL_SIZE])("runs no traffic line over a box %#", (size) => {
		const layout = drawn({ size });
		for (const { from, to } of traffic) {
			const line = layout.lines.get(lineKey(from, to))!;
			const over = [...layout.positions].filter(([id, at]) => id !== from && id !== to && crosses(line, at, size));
			expect([from, to, over.map(([id]) => id)]).toEqual([from, to, []]);
		}
	});

	test("takes a dragged box's lines with it and leaves the others", () => {
		const at = { x: 40, y: 900 };
		const [before, during] = [drawn(), drawn({ held: { id: "x", at } })];
		const [start] = during.lines.get(lineKey("x", "z"))!;
		// The line leaves a side of the box, wherever the box is.
		expect(start!.x).toBeGreaterThanOrEqual(at.x);
		expect(start!.x).toBeLessThanOrEqual(at.x + CARD_SIZE.width);
		expect(start!.y).toBeGreaterThanOrEqual(at.y);
		expect(start!.y).toBeLessThanOrEqual(at.y + CARD_SIZE.height);
		expect(during.lines.get(lineKey("a", "d"))).toBe(before.lines.get(lineKey("a", "d")));
	});

	test("keeps the Internet and the lines to other boxes in place when a public box is dropped left of it", () => {
		const automatic = laidOut(CARD_SIZE);
		const before = drawn();
		const { positions } = drop(before, "z", { x: before.positions.get(INTERNET)!.x - 400, y: 700 }, references);
		const placed = new Map([...positions].filter(([id]) => id !== INTERNET));
		const layout = arrangedMap(automatic, placed, ["c", "z"], references);
		const after = drawnMap({ resting: layout, held: null, references, traffic, kind: "traffic" });
		expect(after.positions.get("z")!.x).toBeLessThan(after.positions.get(INTERNET)!.x);
		expect(after.positions.get(INTERNET)).toEqual(before.positions.get(INTERNET));
		expect(after.lines.get(lineKey("a", "d"))!).toEqual(before.lines.get(lineKey("a", "d"))!);
	});
});

describe("arrangedMap", () => {
	const automatic = laidOut(CARD_SIZE);
	const arranged = (placed: Record<string, Point>, publicIds = ["c", "z"]) =>
		arrangedMap(automatic, new Map(Object.entries(placed)), publicIds, references);
	const at = (layout: ReturnType<typeof arranged>, id: string) => layout.positions.get(id)!;
	const apart = ({ positions }: ReturnType<typeof arranged>) => {
		const places = [...positions.values()];
		return places.every((a, i) => places.slice(i + 1).every((b) => !overlap(a, b)));
	};

	test("keeps the Internet where it was placed when another service becomes public", () => {
		const place = { x: 300, y: -500 };
		expect(at(arranged({ [INTERNET]: place }), INTERNET)).toEqual(place);
		expect(at(arranged({ [INTERNET]: place }, ["a", "c", "z"]), INTERNET)).toEqual(place);
	});

	test("moves a box with no place out of the way of the placed Internet", () => {
		const place = at(automatic, "b");
		const layout = arranged({ [INTERNET]: place });
		expect(at(layout, INTERNET)).toEqual(place);
		expect(at(layout, "b")).not.toEqual(place);
		expect(apart(layout)).toBe(true);
	});

	test("moves the Internet out of the way of a placed resource, whether or not it is placed too", () => {
		const place = { x: 300, y: -500 };
		const both = arranged({ b: place, [INTERNET]: place });
		const automaticPlace = at(arranged({}), INTERNET);
		for (const layout of [both, arranged({ b: automaticPlace })]) expect(apart(layout)).toBe(true);
		expect(at(both, "b")).toEqual(place);
		expect(at(arranged({ b: automaticPlace }), "b")).toEqual(automaticPlace);
	});

	test("has no Internet without a public service, whatever is stored for it", () => {
		expect(arranged({ [INTERNET]: { x: 300, y: -500 } }, []).positions).toEqual(new Map(automatic.positions));
	});

	test("draws the variables' lines as they are without the Internet, even through its box", () => {
		const ends = { a: { x: 0, y: -2000 }, b: { x: 2000, y: -2000 } };
		const between = { x: 1000, y: -2000 };
		const { lines } = arranged(ends, []);
		const withInternet = arranged({ ...ends, [INTERNET]: between });
		expect(withInternet.positions.get(INTERNET)).toEqual(between);
		expect(crosses(lines.get(lineKey("a", "b"))!, between, CARD_SIZE)).toBe(true);
		expect(withInternet.lines).toEqual(lines);
	});
});

test("a held box that left the map is not drawn", () => {
	const held = { id: INTERNET, at: { x: 0, y: 0 } };
	expect(drawn({ publicIds: [], held }).positions.has(INTERNET)).toBe(false);
	expect(drawn({ held, kind: "variables" }).positions.has(INTERNET)).toBe(false);
});
