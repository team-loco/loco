import { describe, expect, test } from "bun:test";

import { arrange, drop, shrink } from "./arrange";
import { CARD_SIZE, PILL_SIZE, lineKey, type MapSize, type Point } from "./geometry";
import { INTERNET } from "./graph";
import { layoutMap } from "./layout";
import { drawnMap, withInternet } from "./lines";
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
		resting: withInternet(laidOut(size), laidOut(size), publicIds),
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
		const layout = withInternet(arrange(automatic, placed, references), automatic, ["c", "z"]);
		const after = drawnMap({ resting: layout, held: null, references, traffic, kind: "traffic" });
		expect(after.positions.get("z")!.x).toBeLessThan(after.positions.get(INTERNET)!.x);
		expect(after.positions.get(INTERNET)).toEqual(before.positions.get(INTERNET));
		expect(after.lines.get(lineKey("a", "d"))!).toEqual(before.lines.get(lineKey("a", "d"))!);
	});
});
