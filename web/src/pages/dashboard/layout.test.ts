import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { describe, expect, test } from "bun:test";

import { addWidget, blocks, countChanges, moveWidget, removeWidget, resizeWidget, rows, spans } from "./layout";
import { isDrawn } from "./widgets";

type Kind = "requests" | "allocated" | "deployments" | "spend";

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

describe("editing", () => {
	const saved = [widget("a", 3), widget("b", 3), widget("c", 6, "deployments")];

	test("adds a copy under its own id", () => {
		const added = addWidget(saved, saved[0]!, "new");
		expect(ids(added)).toEqual(["a", "b", "c", "new"]);
		expect(added[3]!.settings.case).toBe("requests");
	});

	test("moves, resizes and removes one widget", () => {
		expect(ids(moveWidget(saved, "c", "a"))).toEqual(["c", "a", "b"]);
		expect(resizeWidget(saved, "b", 9).map((w) => w.columns)).toEqual([3, 9, 6]);
		expect(ids(removeWidget(saved, "b"))).toEqual(["a", "c"]);
		expect(ids(saved)).toEqual(["a", "b", "c"]);
	});

	test("counts what was added, removed, resized and moved", () => {
		expect(countChanges(saved, [...saved])).toBe(0);
		expect(countChanges(saved, moveWidget(saved, "c", "a"))).toBe(1);
		expect(countChanges(saved, moveWidget(saved, "a", "c"))).toBe(1);
		expect(countChanges(saved, resizeWidget(saved, "a", 4))).toBe(1);
		expect(countChanges(saved, removeWidget(saved, "a"))).toBe(1);
		expect(countChanges(saved, addWidget(removeWidget(saved, "a"), saved[0]!, "d"))).toBe(2);
		expect(countChanges(saved, resizeWidget(resizeWidget(saved, "a", 4), "a", 3))).toBe(0);
	});

	test("keeps the settings of a kind this build does not know", () => {
		// Field 30 of the settings, a kind a later API added.
		const newer = Uint8Array.from([...toBinary(DashboardWidgetSchema, widget("n", 3)).slice(0, 5), 0xf2, 0x01, 0x00]);
		const unknown = fromBinary(DashboardWidgetSchema, newer);
		expect(unknown.settings.case).toBeUndefined();
		expect(isDrawn(unknown, true)).toBe(false);
		const [kept] = resizeWidget(moveWidget([unknown, ...saved], "n", "c"), "n", 4).slice(-1);
		expect([...toBinary(DashboardWidgetSchema, kept!)].slice(-3)).toEqual([0xf2, 0x01, 0x00]);
	});

	test("spend shows only on a hosted installation", () => {
		const spend = widget("s", 3, "spend");
		expect([isDrawn(spend, true), isDrawn(spend, false), isDrawn(spend, undefined)]).toEqual([true, false, false]);
	});
});
