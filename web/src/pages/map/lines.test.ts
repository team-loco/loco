import { describe, expect, test } from "bun:test";

import { ROUTED_MAX, arrange } from "./arrange";
import { CARD_SIZE, PILL_SIZE, lineKey, type MapSize, type Point } from "./geometry";
import { INTERNET } from "./graph";
import { layoutMap } from "./layout";
import { drawnMap } from "./lines";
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
const laidOut = (size: MapSize) =>
	layoutMap(
		ids.map((id) => ({ id, name: id, public: false })),
		references,
		size,
	);
const resting = laidOut(CARD_SIZE);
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
		resting: size === CARD_SIZE ? resting : laidOut(size),
		held: held ?? null,
		references,
		traffic: publicIds.length > 0 ? traffic : traffic.filter(({ from }) => from !== INTERNET),
		publicIds,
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
			const curves = layout.lines.get(lineKey(from, to))!;
			const over = [...layout.positions].filter(([id, at]) => id !== from && id !== to && crosses(curves, at, size));
			expect([from, to, over.map(([id]) => id)]).toEqual([from, to, []]);
		}
	});

	test("takes a dragged box's lines with it and leaves the others", () => {
		const at = { x: 40, y: 900 };
		const [before, during] = [drawn(), drawn({ held: { id: "x", at } })];
		const [start] = during.lines.get(lineKey("x", "z"))![0]!;
		// The line leaves a side of the box, wherever the box is.
		expect(start.x).toBeGreaterThanOrEqual(at.x);
		expect(start.x).toBeLessThanOrEqual(at.x + CARD_SIZE.width);
		expect(start.y).toBeGreaterThanOrEqual(at.y);
		expect(start.y).toBeLessThanOrEqual(at.y + CARD_SIZE.height);
		expect(during.lines.get(lineKey("a", "d"))).toBe(before.lines.get(lineKey("a", "d")));
	});

	test("draws one plain curve for each line of a map with too many to route", () => {
		const many = Array.from({ length: ROUTED_MAX + 1 }, (_, i) => ({ from: `from${String(i)}`, to: `to${String(i)}` }));
		const placed = new Map(
			many.flatMap(({ from, to }, i) => [
				[from, { x: 0, y: i * 100 }],
				[to, { x: 900, y: (ROUTED_MAX - i) * 100 }],
			]),
		);
		const { lines } = arrange({ ...resting, positions: placed }, placed, many);
		expect([...lines.values()].map((curves) => curves.length)).toEqual(many.map(() => 1));
	});
});
