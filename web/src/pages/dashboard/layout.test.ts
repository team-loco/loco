import { create } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { describe, expect, test } from "bun:test";

import {
	addWidget,
	blocks,
	countChanges,
	dropOver,
	moveWidget,
	removeWidget,
	resizeWidget,
	rows,
	spans,
} from "./layout";

type Kind = "requests" | "deployments";

function widget(id: string, columns: number, kind: Kind = "requests"): DashboardWidget {
	return create(DashboardWidgetSchema, { id, columns, settings: { case: kind, value: {} } });
}

const ids = (widgets: readonly DashboardWidget[]) => widgets.map((w) => w.id);
const tiles = (count: number) => Array.from({ length: count }, (_, i) => widget(`t${i.toString()}`, 3));

describe("rows", () => {
	test("a row holds 12 columns, in order", () => {
		const widgets = [widget("a", 7, "deployments"), widget("b", 5, "deployments"), widget("c", 6, "deployments")];
		expect(rows(widgets).map(ids)).toEqual([["a", "b"], ["c"]]);
	});

	test("a row of only narrow tiles holds five, each a fifth wide", () => {
		expect(rows(tiles(6)).map((row) => row.length)).toEqual([5, 1]);
		expect(spans(tiles(6))).toEqual([12, 12, 12, 12, 12, 15]);
		expect(spans(tiles(4))).toEqual([15, 15, 15, 15]);
	});

	test("a narrow table is not a tile", () => {
		const tables = Array.from({ length: 5 }, (_, i) => widget(i.toString(), 3, "deployments"));
		expect(rows(tables).map((row) => row.length)).toEqual([4, 1]);
		expect(rows([...tiles(4), widget("d", 3, "deployments")]).map((row) => row.length)).toEqual([4, 1]);
	});

	test("tile rows and other rows form their own blocks", () => {
		const widgets = [...tiles(6), widget("d", 12, "deployments"), widget("x", 3)];
		expect(blocks(widgets).map((block) => [block.tiles, block.rows.flat().length])).toEqual([
			[true, 6],
			[false, 1],
			[true, 1],
		]);
	});
});

describe("dropping", () => {
	const map = widget("map", 7, "deployments");
	const events = widget("events", 5, "deployments");
	const wide = widget("wide", 12, "deployments");
	const saved = [...tiles(5), map, events, wide];
	const drop = (id: string, over: string, left: boolean, top: boolean, from: readonly DashboardWidget[] = saved) =>
		moveWidget(from, id, dropOver(from, id, over, { left, top, stacked: false })!);
	const layout = (widgets: readonly DashboardWidget[]) => rows(widgets).map(ids);

	test("a tile goes to the left of the first widget of the row below", () => {
		const placed = drop("t4", "map", true, false);
		expect(layout(placed)).toEqual([["t0", "t1", "t2", "t3"], ["t4", "map"], ["events"], ["wide"]]);
		expect(countChanges(saved, placed)).toBe(1);
	});

	test("a tile goes to the right of it, and back to the row above", () => {
		expect(layout(drop("t4", "map", false, false))[1]).toEqual(["map", "t4"]);
		const left = drop("t4", "map", true, false);
		const back = drop("t4", "t3", false, false, left);
		expect(layout(back)).toEqual(layout(saved));
		expect(countChanges(left, back)).toBe(1);
		expect(countChanges(saved, back)).toBe(0);
	});

	test("above or below a full-width widget is a row of its own", () => {
		expect(layout(drop("t4", "wide", true, true)).slice(1)).toEqual([["map", "events"], ["t4"], ["wide"]]);
		expect(layout(drop("t4", "wide", true, false)).slice(1)).toEqual([["map", "events"], ["wide"], ["t4"]]);
	});

	test("a widget dropped above or below a row does not split it or join it", () => {
		expect(layout(drop("wide", "events", true, true)).slice(1)).toEqual([["wide"], ["map", "events"]]);
		const row = [widget("a", 5), widget("b", 7), widget("c", 6), widget("d", 6)];
		expect(layout(drop("c", "b", false, true, row))).toEqual([["c"], ["a", "b"], ["d"]]);
		expect(layout(drop("a", "d", false, false, [...row, widget("e", 5)]))).toEqual([["b"], ["c", "d"], ["a"], ["e"]]);
	});

	test("a widget dropped beside one in the next row joins that row", () => {
		const row = [widget("a", 6), widget("b", 6), widget("c", 6)];
		expect(layout(drop("a", "c", false, false, row))).toEqual([["b"], ["c", "a"]]);
		expect(layout(drop("a", "c", true, false, row))).toEqual([["b"], ["a", "c"]]);
	});

	test("a row keeps its start when a full-width widget goes above it and is removed", () => {
		const row = [widget("a", 3), { ...widget("b", 3), startsRow: true }, wide];
		const above = drop("wide", "b", true, true, row);
		expect(layout(above)).toEqual([["a"], ["wide"], ["b"]]);
		expect(layout(removeWidget(above, "wide"))).toEqual([["a"], ["b"]]);
	});

	test("the rows a move does not touch keep their widgets", () => {
		const below = ["e", "f", "g", "h"].map((id) => widget(id, 6, "deployments"));
		const placed = drop("t4", "map", true, false, [...tiles(5), map, events, ...below]);
		expect(layout(placed).slice(1)).toEqual([["t4", "map"], ["events"], ["e", "f"], ["g", "h"]]);
	});

	test("there and back is no change", () => {
		const pair = [widget("a", 6), widget("b", 6), widget("c", 6)];
		const there = moveWidget(pair, "a", dropOver(pair, "a", "b")!);
		expect(countChanges(pair, moveWidget(there, "a", dropOver(there, "a", "b")!))).toBe(0);
	});

	test("stacked widgets have a top and a bottom half", () => {
		const aim = { left: false, top: true, stacked: true };
		expect(dropOver(saved, "t4", "map", aim)).toEqual({ besideId: "map", side: "before" });
	});

	test("the next widget starts the row its first one leaves", () => {
		const row = [...tiles(2), { ...widget("a", 3), startsRow: true }, widget("b", 3), wide];
		expect(layout(drop("a", "wide", true, false, row))).toEqual([["t0", "t1"], ["b"], ["wide"], ["a"]]);
		expect(layout(removeWidget(row, "a"))).toEqual([["t0", "t1"], ["b"], ["wide"]]);
	});
});

describe("editing", () => {
	const saved = [widget("a", 3), widget("b", 3), widget("c", 6, "deployments")];

	test("adds a copy under its own id", () => {
		const added = addWidget(saved, saved[0]!, "new");
		expect(ids(added)).toEqual(["a", "b", "c", "new"]);
		expect(added[3]!.settings.case).toBe("requests");
	});

	test("moves, resizes and removes one widget", () => {
		expect(ids(moveWidget(saved, "c", dropOver(saved, "c", "a")!))).toEqual(["c", "a", "b"]);
		expect(resizeWidget(saved, "b", 9).map((w) => w.columns)).toEqual([3, 9, 6]);
		expect(ids(removeWidget(saved, "b"))).toEqual(["a", "c"]);
		expect(ids(saved)).toEqual(["a", "b", "c"]);
	});

	test("counts what was added, removed, resized and moved", () => {
		expect(countChanges(saved, [...saved])).toBe(0);
		expect(countChanges(saved, moveWidget(saved, "c", dropOver(saved, "c", "a")!))).toBe(1);
		expect(countChanges(saved, moveWidget(saved, "a", dropOver(saved, "a", "c")!))).toBe(1);
		expect(countChanges(saved, resizeWidget(saved, "a", 4))).toBe(1);
		expect(countChanges(saved, removeWidget(saved, "a"))).toBe(1);
		expect(countChanges(saved, addWidget(removeWidget(saved, "a"), saved[0]!, "d"))).toBe(2);
		expect(countChanges(saved, resizeWidget(resizeWidget(saved, "a", 4), "a", 3))).toBe(0);
	});
});
