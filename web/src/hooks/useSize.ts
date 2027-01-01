import { useCallback, useState } from "react";

interface Size {
	width: number;
	height: number;
}

/** The content size of the element given the returned ref, kept current as it resizes. */
export function useSize(): [Size, (el: HTMLElement | null) => (() => void) | undefined] {
	const [size, setSize] = useState<Size>({ width: 0, height: 0 });
	const measure = useCallback((el: HTMLElement | null) => {
		if (el === null) return undefined;
		const observer = new ResizeObserver(([entry]) => {
			if (entry !== undefined) setSize({ width: entry.contentRect.width, height: entry.contentRect.height });
		});
		observer.observe(el);
		return () => {
			observer.disconnect();
		};
	}, []);
	return [size, measure];
}
