import type { ColumnOrderState } from "@tanstack/react-table";

export function parseOrder(value: unknown): ColumnOrderState {
	return Array.isArray(value) ? value.filter((id): id is string => typeof id === "string") : [];
}

/** The stored order of the column ids; a column it lacks follows the column before it in `ids`. */
export function columnOrder(ids: readonly string[], stored: ColumnOrderState): ColumnOrderState {
	const order = stored.filter((id) => ids.includes(id));
	ids.forEach((id, index) => {
		if (!order.includes(id)) order.splice(index === 0 ? 0 : order.indexOf(ids[index - 1]!) + 1, 0, id);
	});
	return order;
}
