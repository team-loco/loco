import { equals } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { bottom, type Layout, type LayoutItem } from "react-grid-layout/core";

import { widgetKind } from "./widgets";

/** The grid every dashboard is laid out on; both the page and Customize draw it. */
export const COLUMNS = 24;
export const ROW_PX = 24;
export const GAP_PX = 16;
/** The most widgets the API stores in one layout. */
export const MAX_WIDGETS = 30;

/** A card that fills its place, its header as tall as one with a button; what does not fit scrolls. */
export const FILL =
	"*:h-full [&>section>div:first-child]:min-h-9 [&>section>div:last-child]:min-h-0 [&>section>div:last-child]:flex-1 [&>section>div:last-child]:overflow-auto";

export function isTile(widget: DashboardWidget): boolean {
	return widgetKind(widget)?.tile === true;
}

/** Each widget's place as the grid library names it, with the smallest size its card is readable at. */
export function toLayout(widgets: readonly DashboardWidget[]): Layout {
	return widgets.map((widget) => ({
		i: widget.id,
		x: widget.x,
		y: widget.y,
		w: widget.width,
		h: widget.height,
		minW: isTile(widget) ? 4 : 6,
		minH: isTile(widget) ? 4 : 5,
		maxH: 50,
	}));
}

/** The widgets at the places a layout gives them, in reading order. */
export function withLayout(widgets: readonly DashboardWidget[], layout: Layout): DashboardWidget[] {
	const places = new Map(layout.map((item) => [item.i, item]));
	return inReadingOrder(
		widgets.map((widget) => {
			const place = places.get(widget.id);
			return place === undefined ? widget : { ...widget, x: place.x, y: place.y, width: place.w, height: place.h };
		}),
	);
}

export function inReadingOrder(widgets: readonly DashboardWidget[]): DashboardWidget[] {
	return widgets.toSorted((a, b) => a.y - b.y || a.x - b.x);
}

const shared = (aStart: number, aSize: number, bStart: number, bSize: number) =>
	Math.max(0, Math.min(aStart + aSize, bStart + bSize) - Math.max(aStart, bStart));

/** How many cells two places share. */
const overlap = (a: LayoutItem, b: LayoutItem) => shared(a.x, a.w, b.x, b.w) * shared(a.y, a.h, b.y, b.h);

/** Moves everything up over the rows that hold nothing. */
function closeEmptyRows(items: readonly LayoutItem[]): LayoutItem[] {
	const filled = new Set(items.flatMap((item) => Array.from({ length: item.h }, (_, i) => item.y + i)));
	const rows = [...filled].toSorted((a, b) => a - b);
	const rank = new Map(rows.map((row, i) => [row, i]));
	return items.map((item) => ({ ...item, y: rank.get(item.y)! }));
}

/** Where `item` goes when it is in the way of `placed`; `free` is the place the person moved a widget away from. */
function makeRoom(item: LayoutItem, placed: readonly LayoutItem[], free: LayoutItem | undefined): LayoutItem {
	const fits = (place: LayoutItem) =>
		place.x >= 0 && place.x + place.w <= COLUMNS && placed.every((other) => overlap(place, other) === 0);
	const first = placed.find((other) => overlap(item, other) > 0);
	if (first === undefined) return item;
	const mostlyCovered = shared(item.x, item.w, first.x, first.w) > item.w / 2;
	if (free?.w === item.w && free.h === item.h && mostlyCovered) {
		const swapped = { ...item, x: free.x, y: free.y };
		if (fits(swapped)) return swapped;
	}
	if (!mostlyCovered && first.y >= item.y) {
		const beside = { ...item, x: first.x <= item.x ? first.x + first.w : first.x - item.w };
		if (fits(beside)) return beside;
	}
	// The highest place with room is where it is or right under another widget.
	const ends = placed.map((other) => other.y + other.h).filter((y) => y > item.y);
	return ends
		.toSorted((a, b) => a - b)
		.map((y) => ({ ...item, y }))
		.find(fits)!;
}

/**
 * The layout with none over another. The `held` widget keeps its place and the others make room:
 * one of its size takes the place it left, one it covers half of or less slides to its side, and the rest go below.
 */
export function makeWay(layout: Layout, held?: LayoutItem): Layout {
	const placed: LayoutItem[] = held === undefined ? [] : [held];
	const free = layout.find((item) => item.i === held?.i);
	const others = layout.filter((item) => item.i !== held?.i).toSorted((a, b) => a.y - b.y || a.x - b.x);
	for (const item of others) placed.push(makeRoom(item, placed, free));
	const places = new Map(placed.map((item) => [item.i, item]));
	return layout.map((item) => places.get(item.i)!);
}

/** The layout a drop leaves: none over another, and no row empty. */
export function settle(layout: Layout, held?: LayoutItem): Layout {
	return closeEmptyRows(makeWay(layout, held));
}

export function settled(widgets: readonly DashboardWidget[]): DashboardWidget[] {
	return withLayout(widgets, settle(toLayout(widgets)));
}

/** Adds widgets below the others, keeping how they sit beside each other. */
export function addBelow(widgets: readonly DashboardWidget[], added: readonly DashboardWidget[]): DashboardWidget[] {
	const end = bottom(toLayout(widgets));
	return settled([...widgets, ...added.map((widget) => ({ ...widget, y: widget.y + end }))]);
}

export function removeWidget(widgets: readonly DashboardWidget[], id: string): DashboardWidget[] {
	return settled(widgets.filter((widget) => widget.id !== id));
}

/** Moves a widget by a column, or up or down to the next row where the layout changes. */
export function stepWidget(widgets: readonly DashboardWidget[], id: string, dx: number, dy: number) {
	const layout = toLayout(widgets);
	const from = layout.find((item) => item.i === id)!;
	const x = Math.min(COLUMNS - from.w, Math.max(0, from.x + dx));
	for (let y = from.y + dy; y >= 0 && y <= bottom(layout); y += dy) {
		const next = settle(layout, { ...from, x, y });
		const place = next.find((item) => item.i === id)!;
		if (place.x !== from.x || place.y !== from.y) return withLayout(widgets, next);
		if (dy === 0) break;
	}
	return [...widgets];
}

/** Grows or shrinks a widget, within its smallest size and the grid. */
export function growWidget(widgets: readonly DashboardWidget[], id: string, columns: number, rows: number) {
	const layout = toLayout(widgets);
	const from = layout.find((item) => item.i === id)!;
	const w = Math.min(COLUMNS - from.x, Math.max(from.minW!, from.w + columns));
	const h = Math.min(from.maxH!, Math.max(from.minH!, from.h + rows));
	return withLayout(widgets, settle(layout, { ...from, w, h }));
}

const unplaced = (widget: DashboardWidget) => ({ ...widget, x: 0, y: 0, width: 0, height: 0 });

const same = (a: DashboardWidget, b: DashboardWidget) => equals(DashboardWidgetSchema, a, b);

/**
 * How many widgets the person changed. Moving one pushes others, which count only when the person moved or resized them
 * too: `placed` holds the ones they did.
 */
export function countChanges(
	saved: readonly DashboardWidget[],
	draft: readonly DashboardWidget[],
	placed: ReadonlySet<string>,
): number {
	const before = new Map(saved.map((widget) => [widget.id, widget]));
	const after = new Set(draft.map((widget) => widget.id));
	const changed = draft.filter((widget) => {
		const old = before.get(widget.id);
		if (old === undefined) return true;
		return placed.has(widget.id) ? !same(widget, old) : !same(unplaced(widget), unplaced(old));
	}).length;
	const removed = saved.filter((widget) => !after.has(widget.id)).length;
	const pushed = draft.some((widget) => !same(widget, before.get(widget.id) ?? widget));
	return changed + removed || Number(pushed);
}
