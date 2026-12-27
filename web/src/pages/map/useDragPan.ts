import { useRef, type MouseEvent, type PointerEvent } from "react";

/** How far a press moves before it pans and stops being a click. */
const SLOP = 4;

function onScrollbar(element: HTMLElement, press: PointerEvent): boolean {
	const { offsetX, offsetY } = press.nativeEvent;
	return press.target === element && (offsetX >= element.clientWidth || offsetY >= element.clientHeight);
}

/** Mouse drag to pan a scroller, for presses that start inside its own element rather than in a popover. */
export function useDragPan() {
	const pannedRef = useRef(false);
	const pressRef = useRef<AbortController | null>(null);
	return {
		onPointerDown: (event: PointerEvent<HTMLElement>) => {
			pannedRef.current = false;
			// A release the window never heard, as under a context menu, leaves the last press open.
			pressRef.current?.abort();
			const element = event.currentTarget;
			const inside = event.target instanceof Node && element.contains(event.target);
			const primary = event.pointerType === "mouse" && event.button === 0;
			const onContent = inside && !onScrollbar(element, event);
			if (!primary || !onContent) return;
			// The window hears the drag and its release wherever the pointer goes.
			const press = new AbortController();
			pressRef.current = press;
			const { signal } = press;
			let from = { x: event.clientX, y: event.clientY };
			window.addEventListener(
				"pointermove",
				(move) => {
					if (move.buttons === 0) {
						press.abort();
						return;
					}
					const [dx, dy] = [move.clientX - from.x, move.clientY - from.y];
					if (!pannedRef.current && Math.hypot(dx, dy) <= SLOP) return;
					element.scrollBy(-dx, -dy);
					from = { x: move.clientX, y: move.clientY };
					pannedRef.current = true;
				},
				{ signal },
			);
			const release = () => {
				press.abort();
			};
			window.addEventListener("pointerup", release, { signal });
			window.addEventListener("pointercancel", release, { signal });
		},
		onClickCapture: (event: MouseEvent) => {
			// A keyboard click has no detail and no drag before it.
			if (!pannedRef.current || event.detail === 0) return;
			event.preventDefault();
			event.stopPropagation();
		},
	};
}
