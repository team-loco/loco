import { arrayMove } from "@dnd-kit/sortable";
import { create, equals, type MessageInitShape } from "@bufbuild/protobuf";
import {
	DashboardWidgetSchema,
	DeploymentsFilter,
	ErrorStatuses,
	type DashboardWidget,
} from "@gen/loco/user/v1/preferences_pb";

import { widgetKind } from "./widgets";

export const ROW_COLUMNS = 12;
export const MIN_COLUMNS = 3;
/** The most widgets the API stores in one layout. */
export const MAX_WIDGETS = 30;
const TILES_PER_ROW = 5;

const FALLBACK_WIDGETS = [
	{ id: "requests", columns: 3, settings: { case: "requests", value: {} } },
	{ id: "errors", columns: 3, settings: { case: "errors", value: { statuses: ErrorStatuses.SERVER } } },
	{ id: "bandwidth-out", columns: 3, settings: { case: "bandwidthOut", value: {} } },
	{ id: "spend", columns: 3, settings: { case: "spend", value: {} } },
	{ id: "allocated", columns: 3, settings: { case: "allocated", value: {} } },
	{ id: "service-map", columns: 7, settings: { case: "serviceMap", value: {} } },
	{ id: "error-events", columns: 5, settings: { case: "errorEvents", value: { rows: 5 } } },
	{
		id: "deployments",
		columns: 12,
		settings: { case: "deployments", value: { filter: DeploymentsFilter.ALL, rows: 10 } },
	},
	{ id: "builds", columns: 6, settings: { case: "builds", value: { rows: 5 } } },
	{ id: "jobs", columns: 6, settings: { case: "jobs", value: {} } },
].map((widget) => create(DashboardWidgetSchema, widget as MessageInitShape<typeof DashboardWidgetSchema>));

/** The layout drawn while the person's own cannot be read: the API's default one, with Spend only on the hosted service. */
export function fallbackLayout(multiTenant: boolean): DashboardWidget[] {
	return multiTenant ? FALLBACK_WIDGETS : FALLBACK_WIDGETS.filter((widget) => widget.id !== "spend");
}

export function isTile(widget: DashboardWidget): boolean {
	return widget.columns === MIN_COLUMNS && widgetKind(widget)?.tile === true;
}

/** Whether a row takes one more widget: it fits the 12 columns, or is the next of five tiles. */
function takes(row: readonly DashboardWidget[], used: number, widget: DashboardWidget): boolean {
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
	return widgets.filter((widget) => widget.id !== id);
}

export function resizeWidget(widgets: readonly DashboardWidget[], id: string, columns: number) {
	return widgets.map((widget) => (widget.id === id ? { ...widget, columns } : widget));
}

/** Puts the widget `id` where `overId` is. */
export function moveWidget(widgets: readonly DashboardWidget[], id: string, overId: string) {
	const from = widgets.findIndex((widget) => widget.id === id);
	const to = widgets.findIndex((widget) => widget.id === overId);
	return arrayMove([...widgets], from, to);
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
	const edited = kept.filter(({ widget, old }) => !equals(DashboardWidgetSchema, widget, old.widget)).length;
	const moved = kept.length - longestRise(kept.map(({ old }) => old.index));
	return added + removed + edited + moved;
}
