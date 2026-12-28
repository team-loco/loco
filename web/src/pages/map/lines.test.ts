import { describe, expect, test } from "bun:test";

import { CARD_SIZE, PILL_SIZE, lineKey, type MapLayout } from "./geometry";
import { INTERNET } from "./graph";
import { layoutMap } from "./layout";
import { lineLayouts } from "./lines";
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
const resting = layoutMap(
	ids.map((id) => ({ id, name: id })),
	references,
	CARD_SIZE,
);
const drawn = (held: { id: string; layout: MapLayout } | null = null, size = CARD_SIZE) =>
	lineLayouts({
		resting:
			size === CARD_SIZE
				? resting
				: layoutMap(
						ids.map((id) => ({ id, name: id })),
						references,
						size,
					),
		held,
		publicIds: ["c", "z"],
		traffic,
	});

describe("lineLayouts", () => {
	test("has every box at the same place for both kinds of line, the Internet left of them all", () => {
		const layouts = drawn();
		for (const id of [...ids, INTERNET])
			expect(layouts.traffic.positions.get(id)).toEqual(layouts.variables.positions.get(id));
		for (const id of ids) {
			expect(layouts.variables.positions.get(id)).toEqual(resting.positions.get(id));
			expect(layouts.variables.positions.get(INTERNET)!.x + CARD_SIZE.width).toBeLessThan(resting.positions.get(id)!.x);
		}
	});

	test.each([CARD_SIZE, PILL_SIZE])("runs no traffic line over a box %#", (size) => {
		const { traffic: layout } = drawn(null, size);
		for (const { from, to } of traffic) {
			const curves = layout.lines.get(lineKey(from, to))!;
			const over = [...layout.positions].filter(([id, at]) => id !== from && id !== to && crosses(curves, at, size));
			expect([from, to, over.map(([id]) => id)]).toEqual([from, to, []]);
		}
	});

	test("takes a dragged box's traffic lines with it", () => {
		const at = { x: 40, y: 900 };
		const held = { id: "x", layout: { ...resting, positions: new Map(resting.positions).set("x", at) } };
		const line = drawn(held).traffic.lines.get(lineKey("x", "z"))!;
		expect(Math.abs(line[0]![0].y - (at.y + CARD_SIZE.height / 2))).toBeLessThan(CARD_SIZE.height / 2);
	});
});
