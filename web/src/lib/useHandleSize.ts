import { useCallback, useState } from "react";

/**
 * The rendered widths of a resize handle's parent, of the window and of the data table around it (0 outside one), for
 * the handle's bounds. A layout can draw the parent at another width than the one asked for. Null until measured; pass
 * `ref` to the handle.
 */
export function useHandleSize() {
	const [size, setSize] = useState<{ width: number; viewport: number; table: number } | null>(null);
	const ref = useCallback((handle: HTMLElement | null) => {
		const parent = handle?.parentElement;
		if (!parent) return undefined;
		const table = handle.closest('[data-slot="data-table"]');
		const observer = new ResizeObserver(() => {
			const next = { width: parent.offsetWidth, viewport: window.innerWidth, table: table?.clientWidth ?? 0 };
			setSize((last) =>
				last?.width === next.width && last.viewport === next.viewport && last.table === next.table ? last : next,
			);
		});
		observer.observe(parent);
		observer.observe(document.documentElement);
		if (table) observer.observe(table);
		return () => {
			observer.disconnect();
		};
	}, []);
	return { ref, size };
}
