import { useRef, type MouseEvent, type PointerEvent } from "react";

/** How far a press moves before it pans and stops being a click. */
const SLOP = 4;

/** Mouse drag to pan a scroller, for presses that start inside its own element rather than in a popover. */
export function useDragPan() {
	const pressRef = useRef<{ x: number; y: number; panned: boolean } | null>(null);
	return {
		onPointerDown: (event: PointerEvent<HTMLElement>) => {
			const inside = event.target instanceof Node && event.currentTarget.contains(event.target);
			const primary = event.pointerType === "mouse" && event.button === 0;
			pressRef.current = inside && primary ? { x: event.clientX, y: event.clientY, panned: false } : null;
		},
		onPointerMove: (event: PointerEvent<HTMLElement>) => {
			const start = pressRef.current;
			if (start === null || event.buttons !== 1) return;
			const [dx, dy] = [event.clientX - start.x, event.clientY - start.y];
			if (!start.panned && Math.hypot(dx, dy) <= SLOP) return;
			event.currentTarget.scrollBy(-dx, -dy);
			pressRef.current = { x: event.clientX, y: event.clientY, panned: true };
		},
		onClickCapture: (event: MouseEvent) => {
			// A keyboard click has no detail and no drag before it.
			if (pressRef.current?.panned !== true || event.detail === 0) return;
			event.preventDefault();
			event.stopPropagation();
		},
	};
}
