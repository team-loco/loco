import { equals } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { widgetKind } from "./widgets";

export const ROW_COLUMNS = 12;
export const MIN_COLUMNS = 3;
/** The most widgets the API stores in one layout. */
export const MAX_WIDGETS = 30;
const TILES_PER_ROW = 5;

/** A widget as tall as its row, its header as tall as one with a button: the cards beside each other line up. */
export const ROW_SECTION = "*:h-full [&>section>div:first-child]:min-h-9 [&>section>div:last-child]:flex-1";

export function isTile(widget: DashboardWidget): boolean {
	return widget.columns === MIN_COLUMNS && widgetKind(widget)?.tile === true;
}

/** Whether a row has room for one more widget: it fits the 12 columns, or is the next of five tiles. */
function hasRoom(row: readonly DashboardWidget[], widget: DashboardWidget): boolean {
	const used = row.reduce((sum, member) => sum + member.columns, 0);
	const fits = used + widget.columns <= ROW_COLUMNS;
	const oneMoreTile = row.length < TILES_PER_ROW && [...row, widget].every(isTile);
	return fits || oneMoreTile;
}

/** The widgets in order, split into rows. */
export function rows(widgets: readonly DashboardWidget[]): DashboardWidget[][] {
	const result: DashboardWidget[][] = [];
	for (const widget of widgets) {
		const row = result.at(-1);
		if (row !== undefined && !widget.startsRow && hasRoom(row, widget)) row.push(widget);
		else result.push([widget]);
	}
	return result;
}

export interface Block {
	/** Whether every widget is a narrow tile. */
	tiles: boolean;
	rows: DashboardWidget[][];
}

/** Neighbouring rows that lay out alike: tile rows in one block, the other rows in another. */
export function blocks(widgets: readonly DashboardWidget[]): Block[] {
	const result: Block[] = [];
	for (const row of rows(widgets)) {
		const tiles = row.every(isTile);
		const block = result.at(-1);
		if (block?.tiles === tiles) block.rows.push(row);
		else result.push({ tiles, rows: [row] });
	}
	return result;
}

/** How many tiles share the width of a row of tiles. */
export function tilesPerRow(row: readonly DashboardWidget[]): number {
	return row.length === TILES_PER_ROW ? TILES_PER_ROW : ROW_COLUMNS / MIN_COLUMNS;
}

/** The parts of 60 each widget takes of its row, which divides into both twelfths and fifths. */
export function spans(widgets: readonly DashboardWidget[]): number[] {
	return rows(widgets).flatMap((row) =>
		row.map((widget) => (row.every(isTile) ? 60 / tilesPerRow(row) : widget.columns * 5)),
	);
}

export function addWidget(widgets: readonly DashboardWidget[], template: DashboardWidget, id: string) {
	return [...widgets, { ...template, id }];
}

export function removeWidget(widgets: readonly DashboardWidget[], id: string) {
	const row = rows(widgets).find((members) => members.some((widget) => widget.id === id));
	const rest = widgets.filter((widget) => widget.id !== id);
	// The row stays when its first widget leaves: the next one starts it, unless it already does.
	const heir = row?.[0]?.id === id && row[0].startsRow ? row[1]?.id : undefined;
	if (heir === undefined || rows(rest).some((members) => members[0]!.id === heir)) return rest;
	return rest.map((widget) => (widget.id === heir ? { ...widget, startsRow: true } : widget));
}

export function resizeWidget(widgets: readonly DashboardWidget[], id: string, columns: number) {
	return widgets.map((widget) => (widget.id === id ? { ...widget, columns } : widget));
}

/** Where on a widget the pointer is, and whether the widget fills the grid, above the next one. */
export interface Aim {
	left: boolean;
	top: boolean;
	stacked: boolean;
}

/** Where a dragged widget goes: in the row of another one, or in a row of its own above or below that row. */
export interface Drop {
	besideId: string;
	side: "before" | "after" | "above" | "below";
}

/**
 * Where the widget `id` goes when dropped over `overId`; undefined over itself. In its own row, or with no pointer, it
 * takes the other's place. In another row it goes on the side the pointer is on, and above or below the row when the
 * two do not fit side by side.
 */
export function dropOver(widgets: readonly DashboardWidget[], id: string, overId: string, aim?: Aim): Drop | undefined {
	if (id === overId) return undefined;
	const from = widgets.findIndex((widget) => widget.id === id);
	const to = widgets.findIndex((widget) => widget.id === overId);
	const moved = widgets[from]!;
	const over = widgets[to]!;
	const sameRow = rows(widgets).some((row) => row.includes(moved) && row.includes(over));
	if (aim === undefined || sameRow) return { besideId: overId, side: to < from ? "before" : "after" };
	if (aim.stacked) return { besideId: overId, side: aim.top ? "before" : "after" };
	if (moved.columns + over.columns <= ROW_COLUMNS) return { besideId: overId, side: aim.left ? "before" : "after" };
	return { besideId: overId, side: aim.top ? "above" : "below" };
}

/** The layout that draws these rows: a widget starts its row when it did before, or when the row above has room for it. */
function fromRows(grid: readonly DashboardWidget[][]): DashboardWidget[] {
	return grid.flatMap((row, i) =>
		row.map((widget, j) => {
			const before = j === 0 ? grid[i - 1] : undefined;
			return { ...widget, startsRow: before !== undefined && (widget.startsRow || hasRoom(before, widget)) };
		}),
	);
}

/**
 * The rows without one widget. A row that had wrapped for lack of room goes back up when all of it fits, unless it holds
 * `besideId`, where the widget goes.
 */
function rowsWithout(widgets: readonly DashboardWidget[], id: string, besideId: string): DashboardWidget[][] {
	const grid = rows(widgets);
	const at = grid.findIndex((row) => row.some((widget) => widget.id === id));
	const left = grid[at]!.filter((widget) => widget.id !== id);
	const next = grid[at + 1] ?? [];
	const joined = [...left, ...next];
	const isTarget = next.some((widget) => widget.id === besideId);
	if (!isTarget && rows(joined).length === 1) return grid.toSpliced(at, 2, joined);
	return grid.toSpliced(at, 1, ...(left.length > 0 ? [left] : []));
}

/** Moves one widget. Every other row keeps its widgets; those a full row has no more room for get the next row. */
export function moveWidget(widgets: readonly DashboardWidget[], id: string, { besideId, side }: Drop) {
	const moved = { ...widgets.find((widget) => widget.id === id)!, startsRow: false };
	return fromRows(
		rowsWithout(widgets, id, besideId).flatMap((row) => {
			const at = row.findIndex((widget) => widget.id === besideId);
			if (at === -1) return [row];
			if (side === "above") return [[moved], row];
			if (side === "below") return [row, [moved]];
			const joined = row.toSpliced(side === "before" ? at : at + 1, 0, moved);
			return rows(joined.map((widget) => ({ ...widget, startsRow: false })));
		}),
	);
}

/** The length of the longest increasing subsequence. */
function longestRise(values: readonly number[]): number {
	const lengths: number[] = [];
	for (const [i, value] of values.entries()) {
		const before = lengths.filter((_, j) => values[j]! < value);
		lengths[i] = 1 + Math.max(0, ...before);
	}
	return Math.max(0, ...lengths);
}

/** How many widgets the draft adds, removes, edits or moves. */
export function countChanges(saved: readonly DashboardWidget[], draft: readonly DashboardWidget[]): number {
	const before = new Map(saved.map((widget, index) => [widget.id, { widget, index }]));
	const kept = draft.flatMap((widget) => {
		const old = before.get(widget.id);
		return old === undefined ? [] : [{ widget, old }];
	});
	const added = draft.length - kept.length;
	const removed = saved.length - kept.length;
	const edited = kept.filter(
		({ widget, old }) => !equals(DashboardWidgetSchema, { ...widget, startsRow: old.widget.startsRow }, old.widget),
	).length;
	const reordered = kept.length - longestRise(kept.map(({ old }) => old.index));
	const rowStarts = kept.some(({ widget, old }) => widget.startsRow !== old.widget.startsRow);
	// A row start follows from the other changes, except when it is all that a move changed.
	return added + removed + edited + reordered || Number(rowStarts);
}
