import { useCallback, useState } from "react";

/**
 * The rendered width of a resize handle's parent, and the window's, for the handle's ARIA values. A layout can draw
 * the parent at another width than the one asked for. Null until measured; pass `ref` to the handle.
 */
export function useHandleSize() {
	const [size, setSize] = useState<{ width: number; viewport: number } | null>(null);
	const ref = useCallback((handle: HTMLElement | null) => {
		const parent = handle?.parentElement;
		if (!parent) return undefined;
		const observer = new ResizeObserver(() => {
			setSize({ width: parent.offsetWidth, viewport: window.innerWidth });
		});
		observer.observe(parent);
		observer.observe(document.documentElement);
		return () => {
			observer.disconnect();
		};
	}, []);
	return { ref, size };
}
