import type { ColumnVisibilityState } from "@tanstack/react-table";
import { createParser } from "nuqs";

export interface VisibilityColumn {
	id: string;
	enableHiding?: boolean;
	meta?: { defaultHidden?: boolean; pinEnd?: boolean; primary?: boolean };
}

export function columnCanHide(column: VisibilityColumn): boolean {
	if (column.meta?.pinEnd === true || column.meta?.primary === true) return false;
	return column.enableHiding !== false;
}

export function defaultColumnVisibility(columns: readonly VisibilityColumn[]): ColumnVisibilityState {
	return Object.fromEntries(
		columns.filter(columnCanHide).map((column) => [column.id, column.meta?.defaultHidden !== true]),
	);
}

export function parseColumnVisibility(value: unknown): ColumnVisibilityState {
	if (typeof value !== "object" || value === null) return {};
	return Object.fromEntries(
		Object.entries(value).filter((entry): entry is [string, boolean] => typeof entry[1] === "boolean"),
	);
}

export function columnVisibilityParser(columns: readonly VisibilityColumn[]) {
	const hideable = columns.filter(columnCanHide);
	const visibleIds = (visibility: ColumnVisibilityState) =>
		hideable
			.filter((column) => visibility[column.id] !== false)
			.map((column) => column.id)
			.join(",");
	return createParser<ColumnVisibilityState>({
		parse: (raw) => {
			const wanted = new Set(raw.split(","));
			return Object.fromEntries(hideable.map((column) => [column.id, wanted.has(column.id)]));
		},
		serialize: visibleIds,
		eq: (a, b) => visibleIds(a) === visibleIds(b),
	}).withDefault(defaultColumnVisibility(columns));
}
