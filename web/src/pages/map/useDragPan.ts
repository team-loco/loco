import { useRef, type MouseEvent, type PointerEvent } from "react";

/** How far a press moves before it pans and stops being a click. */
export const SLOP = 4;

function onScrollbar(element: HTMLElement, press: PointerEvent): boolean {
	const { offsetX, offsetY } = press.nativeEvent;
	return press.target === element && (offsetX >= element.clientWidth || offsetY >= element.clientHeight);
}

/** What a drag moves in place of the scroller. */
export interface Drag {
	move: (event: { clientX: number; clientY: number }) => void;
	/** `kept` is false when the pointer was taken away, which undoes the drag. */
	end: (kept: boolean) => void;
}

/** Takes a drag over, given what it presses and where. */
export type Grab = (target: Element, press: { clientX: number; clientY: number }) => Drag | undefined;

/**
 * Mouse drag to pan a scroller, for presses that start inside its own element rather than in a popover. `grab` can
 * take a drag over, given where its press began.
 */
export function useDragPan(grab?: Grab) {
	const pannedRef = useRef(false);
	const releaseRef = useRef<(() => void) | null>(null);
	return {
		onPointerDown: (event: PointerEvent<HTMLElement>) => {
			// A release the window never heard, as under a context menu, leaves the last press open.
			releaseRef.current?.();
			pannedRef.current = false;
			const element = event.currentTarget;
			const inside = event.target instanceof Node && element.contains(event.target);
			const primary = event.pointerType === "mouse" && event.button === 0;
			const onContent = inside && !onScrollbar(element, event);
			if (!primary || !onContent) return;
			// The window hears the drag and its release wherever the pointer goes.
			const press = new AbortController();
			const { signal } = press;
			const { target, clientX, clientY } = event;
			let drag: Drag | undefined;
			let from = { x: event.clientX, y: event.clientY };
			window.addEventListener(
				"pointermove",
				(move) => {
					if (move.buttons === 0) {
						release();
						return;
					}
					const [dx, dy] = [move.clientX - from.x, move.clientY - from.y];
					if (!pannedRef.current && Math.hypot(dx, dy) <= SLOP) return;
					if (!pannedRef.current && target instanceof Element) drag = grab?.(target, { clientX, clientY });
					pannedRef.current = true;
					if (drag === undefined) element.scrollBy(-dx, -dy);
					else drag.move(move);
					from = { x: move.clientX, y: move.clientY };
				},
				{ signal },
			);
			const finish = (kept: boolean) => {
				press.abort();
				releaseRef.current = null;
				drag?.end(kept);
			};
			const release = () => {
				finish(true);
			};
			releaseRef.current = release;
			window.addEventListener("pointerup", release, { signal });
			window.addEventListener(
				"pointercancel",
				() => {
					finish(false);
				},
				{ signal },
			);
		},
		onClickCapture: (event: MouseEvent) => {
			// A keyboard click has no detail and no drag before it.
			if (!pannedRef.current || event.detail === 0) return;
			event.preventDefault();
			event.stopPropagation();
		},
	};
}
