import { create } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { describe, expect, test } from "bun:test";

import {
	addBelow,
	countChanges,
	growWidget,
	removeWidget,
	settle,
	settled,
	stepWidget,
	toLayout,
	withLayout,
} from "./layout";

type Box = readonly [x: number, y: number, width: number, height: number];

function widget(id: string, [x, y, width, height]: Box, kind: "requests" | "deployments" = "deployments") {
	return create(DashboardWidgetSchema, { id, x, y, width, height, settings: { case: kind, value: {} } });
}

const boxes = (widgets: readonly DashboardWidget[]) =>
	Object.fromEntries(widgets.map((w) => [w.id, [w.x, w.y, w.width, w.height]]));

/** A tile above a map and a list side by side. */
const layout = [widget("tile", [0, 0, 6, 5], "requests"), widget("map", [0, 5, 14, 9]), widget("list", [14, 5, 10, 9])];
const none = new Set<string>();

/** The layout with one widget dropped at a place. */
function drop(widgets: readonly DashboardWidget[], id: string, x: number, y: number) {
	const item = toLayout(widgets).find((one) => one.i === id)!;
	return boxes(withLayout(widgets, settle(toLayout(widgets), { ...item, x, y })));
}

const tiles = ["a", "b", "c", "d"].map((id, i) => widget(id, [i * 6, 0, 6, 5], "requests"));
const page = [...tiles, widget("map", [0, 5, 14, 9]), widget("list", [14, 5, 10, 9]), widget("wide", [0, 14, 24, 9])];

describe("dropping a widget", () => {
	test("a tile dropped on the left of the map stays there and the map slides over", () => {
		const dropped = drop(page, "a", 0, 5);
		expect(dropped).toMatchObject({ a: [0, 5, 6, 5], b: [6, 0, 6, 5], map: [6, 5, 14, 9] });
		// The list has no room left beside the map.
		expect(dropped).toMatchObject({ list: [14, 14, 10, 9], wide: [0, 23, 24, 9] });
	});

	test("widgets of one size swap places", () => {
		expect(drop(page, "a", 12, 0)).toMatchObject({ c: [0, 0, 6, 5], b: [6, 0, 6, 5], a: [12, 0, 6, 5] });
	});

	test("a widget as wide as the one under it goes above it", () => {
		const stack = [widget("top", [0, 0, 12, 5]), widget("low", [0, 5, 12, 9])];
		expect(drop(stack, "low", 0, 0)).toEqual({ low: [0, 0, 12, 9], top: [0, 9, 12, 5] });
	});

	test("a widget dropped in an empty place moves nothing else", () => {
		const gap = [widget("a", [0, 0, 6, 5]), widget("b", [6, 0, 6, 9])];
		expect(drop(gap, "a", 18, 2)).toEqual({ a: [18, 2, 6, 5], b: [6, 0, 6, 9] });
	});

	test("whatever is dropped wherever, nothing overlaps and no row is empty", () => {
		for (const { id, width } of page)
			for (let x = 0; x <= 24 - width; x++)
				for (let y = 0; y < 30; y++) {
					const places = Object.values(drop(page, id, x, y)) as unknown as Box[];
					const cells = places.flatMap(([left, top, w, h]) =>
						Array.from({ length: w * h }, (_, i) => `${String(left + (i % w))},${String(top + Math.floor(i / w))}`),
					);
					expect(new Set(cells).size).toBe(cells.length);
					expect(places.every(([left, top, w]) => left >= 0 && top >= 0 && left + w <= 24)).toBe(true);
					const end = Math.max(...places.map(([, top, , h]) => top + h));
					expect(new Set(cells.map((cell) => cell.split(",")[1])).size).toBe(end);
				}
	});
});

describe("the grid", () => {
	test("empty rows close and a place beside a widget stays empty", () => {
		const apart = [widget("a", [0, 3, 6, 5]), widget("b", [6, 5, 6, 5]), widget("c", [0, 20, 6, 5])];
		expect(boxes(settled(apart))).toEqual({ a: [0, 0, 6, 5], b: [6, 2, 6, 5], c: [0, 7, 6, 5] });
	});

	test("widgets saved over each other are drawn apart", () => {
		const over = settled([widget("a", [0, 0, 12, 5]), widget("b", [6, 2, 12, 5])]);
		expect(boxes(over)).toEqual({ a: [0, 0, 12, 5], b: [6, 5, 12, 5] });
	});

	test("added widgets keep their places beside each other, below the rest", () => {
		const added = addBelow([widget("a", [0, 0, 24, 5])], [widget("b", [0, 0, 12, 5]), widget("c", [12, 0, 12, 7])]);
		expect(boxes(added)).toEqual({ a: [0, 0, 24, 5], b: [0, 5, 12, 5], c: [12, 5, 12, 7] });
	});

	test("the rows a removed widget leaves empty close", () => {
		expect(boxes(removeWidget(layout, "tile"))).toEqual({ map: [0, 0, 14, 9], list: [14, 0, 10, 9] });
	});
});

describe("the arrow keys", () => {
	test("move a widget by a column, and not past the edge", () => {
		expect(boxes(stepWidget(layout, "tile", 1, 0))["tile"]).toEqual([1, 0, 6, 5]);
		expect(boxes(stepWidget(layout, "tile", -1, 0))["tile"]).toEqual([0, 0, 6, 5]);
	});

	test("down and up carry a widget past another one", () => {
		const stack = [widget("a", [0, 0, 12, 5]), widget("b", [0, 5, 12, 9])];
		const below = stepWidget(stack, "a", 0, 1);
		expect(boxes(below)).toEqual({ b: [0, 0, 12, 9], a: [0, 9, 12, 5] });
		expect(boxes(stepWidget(below, "a", 0, -1))).toEqual(boxes(stack));
	});

	test("resize a widget within its smallest size and the grid", () => {
		const row = [widget("a", [0, 0, 7, 6]), widget("b", [0, 6, 7, 6])];
		expect(boxes(growWidget(row, "a", 1, 1))).toEqual({ a: [0, 0, 8, 7], b: [0, 7, 7, 6] });
		expect(boxes(growWidget(row, "a", -5, -5))["a"]).toEqual([0, 0, 6, 5]);
		expect(boxes(growWidget([widget("a", [18, 0, 6, 5])], "a", 1, 0))["a"]).toEqual([18, 0, 6, 5]);
	});
});

describe("counting changes", () => {
	const moved = withLayout(
		layout,
		toLayout(layout).map((item) => ({ ...item, y: item.i === "tile" ? 9 : 0 })),
	);

	test("a moved widget counts, and those it pushed do not", () => {
		expect(countChanges(layout, moved, new Set(["tile"]))).toBe(1);
		expect(countChanges(layout, moved, new Set(["tile", "map"]))).toBe(2);
		expect(countChanges(layout, layout, new Set(["tile"]))).toBe(0);
	});

	test("a widget put back counts once while the others are still displaced", () => {
		const back = moved.map((w) => (w.id === "tile" ? layout[0]! : w));
		expect(countChanges(layout, back, new Set(["tile"]))).toBe(1);
	});

	test("added, removed and edited widgets count once each", () => {
		const edited = { ...layout[1]!, rangeSeconds: 3600 };
		const added = widget("new", [0, 30, 6, 5]);
		expect(countChanges(layout, [edited, layout[2]!, added], none)).toBe(3);
	});
});
