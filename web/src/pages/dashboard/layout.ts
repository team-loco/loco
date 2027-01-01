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

/** Whether a row takes one more widget that starts no row: it fits the 12 columns, or is the next of five tiles. */
function takes(row: readonly DashboardWidget[], used: number, widget: DashboardWidget): boolean {
	if (widget.startsRow) return false;
	const fits = used + widget.columns <= ROW_COLUMNS;
	const oneMoreTile = row.length < TILES_PER_ROW && [...row, widget].every(isTile);
	return fits || oneMoreTile;
}

/** The widgets in order, split into rows. */
export function rows(widgets: readonly DashboardWidget[]): DashboardWidget[][] {
	const result: DashboardWidget[][] = [];
	let used = 0;
	for (const widget of widgets) {
		const row = result.at(-1);
		if (row !== undefined && takes(row, used, widget)) {
			row.push(widget);
			used += widget.columns;
		} else {
			result.push([widget]);
			used = widget.columns;
		}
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

/** Which half of a widget the pointer is over. */
export interface Half {
	left: boolean;
	top: boolean;
}

/** Where a dragged widget goes: beside another one, and whether it is the first of a row there. */
export interface Drop {
	besideId: string;
	before: boolean;
	startsRow: boolean;
}

/**
 * Where the widget `id` goes when dropped over `overId`; undefined over itself. In its own row, or with no pointer, it
 * takes the other's place. In another row it goes on the side the pointer is on, and above or below the whole row when
 * the two do not fit side by side.
 */
export function dropOver(
	widgets: readonly DashboardWidget[],
	id: string,
	overId: string,
	half?: Half,
): Drop | undefined {
	const from = widgets.findIndex((widget) => widget.id === id);
	const to = widgets.findIndex((widget) => widget.id === overId);
	const moved = widgets[from];
	const over = widgets[to];
	const row = rows(widgets).find((members) => members.some((widget) => widget.id === overId));
	if (moved === undefined || over === undefined || row === undefined || from === to) return undefined;
	const at = (beside: DashboardWidget, before: boolean) => ({
		besideId: beside.id,
		before,
		startsRow: before && beside === row[0],
	});
	if (half === undefined || row.includes(moved)) return at(over, to < from);
	if (moved.columns + over.columns <= ROW_COLUMNS) return at(over, half.left);
	return half.top ? at(row[0]!, true) : at(row.at(-1)!, false);
}

export function moveWidget(widgets: readonly DashboardWidget[], id: string, { besideId, before, startsRow }: Drop) {
	const moved = widgets.find((widget) => widget.id === id);
	if (moved === undefined) return [...widgets];
	return removeWidget(widgets, id).flatMap((widget) => {
		if (widget.id !== besideId) return [widget];
		const placed = { ...moved, startsRow };
		return before ? [placed, { ...widget, startsRow: widget.startsRow && !startsRow }] : [widget, placed];
	});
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
	const starting = kept.filter(({ widget, old }) => widget.startsRow && !old.widget.startsRow).length;
	const joining = kept.filter(({ widget, old }) => !widget.startsRow && old.widget.startsRow).length;
	// One move can change the order, start a row with one widget and take that from another.
	return added + removed + edited + Math.max(reordered, starting, joining);
}
