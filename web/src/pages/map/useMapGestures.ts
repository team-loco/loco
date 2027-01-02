import { useEffect, useEffectEvent, type RefObject } from "react";

import type { Point } from "./geometry";
import { SLOP, type Drag, type Grab } from "./useDragPan";

/** How long a finger rests on a box to pick it up: shorter than the browser's own long press. */
const HOLD_MS = 400;
/** How much one pixel of a wheel zooms. A trackpad reports a pinch as a wheel with Ctrl, in few pixels. */
const PINCH_RATE = 0.01;
const WHEEL_RATE = 0.002;
/** The most one wheel event zooms, which a notch of a mouse wheel reaches. */
const WHEEL_MAX = 0.1;

/** What the fingers on the map do. A finger that does none of these scrolls it. */
type Touch =
	| { kind: "waiting"; from: Point }
	| { kind: "dragging"; drag: Drag; from: Point; moved: boolean }
	| { kind: "pinching"; distance: number; middle: Point };

const pointOf = ({ clientX, clientY }: { clientX: number; clientY: number }): Point => ({ x: clientX, y: clientY });
const distance = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y);

function pinchOf([one, other]: globalThis.Touch[]) {
	const [a, b] = [pointOf(one!), pointOf(other!)];
	// Fingers that touch count as a pixel apart, which keeps the zoom a number.
	return { distance: Math.max(1, distance(a, b)), middle: { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 } };
}

/**
 * Zooms on a pinch and on a wheel turned with Ctrl or Cmd, and moves a box a finger held. Every other wheel and
 * swipe stays the browser's, which scrolls the map and then the page. Without `zoomBy`, so do those two.
 */
export function useMapGestures(
	ref: RefObject<HTMLElement | null>,
	{
		zoomBy,
		grab,
	}: {
		/** Zooms by a factor, with what was at `from` on screen at `to`. */
		zoomBy?: (factor: number, from: Point, to: Point) => void;
		grab: Grab;
	},
) {
	const zooms = zoomBy !== undefined;
	const onZoom = useEffectEvent((factor: number, from: Point, to: Point) => {
		zoomBy?.(factor, from, to);
	});
	const onGrab = useEffectEvent(grab);
	useEffect(() => {
		const element = ref.current!;
		const listening = new AbortController();
		const { signal } = listening;
		let touch: Touch | undefined;
		let hold: number | undefined;
		const finish = (kept: boolean) => {
			clearTimeout(hold);
			if (touch?.kind === "dragging") touch.drag.end(kept && touch.moved);
			touch = undefined;
		};
		const fingersOn = (event: TouchEvent) =>
			[...event.touches].filter((finger) => finger.target instanceof Node && element.contains(finger.target));
		const lift = (event: Event) => {
			// Otherwise the browser clicks the box that was let go.
			if (touch?.kind === "dragging") event.preventDefault();
			finish(event.target instanceof Node && element.contains(event.target));
		};
		const cancel = () => {
			finish(false);
		};
		element.addEventListener(
			"wheel",
			(event) => {
				if (!zooms || (!event.ctrlKey && !event.metaKey)) return;
				event.preventDefault();
				const turned = -event.deltaY * (event.ctrlKey ? PINCH_RATE : WHEEL_RATE);
				const at = pointOf(event);
				onZoom(Math.exp(Math.max(-WHEEL_MAX, Math.min(WHEEL_MAX, turned))), at, at);
			},
			{ passive: false, signal },
		);
		element.addEventListener(
			"touchstart",
			(event) => {
				const { target } = event;
				const fingers = fingersOn(event);
				// On what the finger landed on: a box that leaves the page still hears its touch end, and the map doesn't.
				target?.addEventListener("touchend", lift, { passive: false, signal });
				target?.addEventListener("touchcancel", cancel, { signal });
				if (touch?.kind === "dragging") return;
				finish(false);
				if (fingers.length === 2 && zooms) touch = { kind: "pinching", ...pinchOf(fingers) };
				if (fingers.length !== 1 || !(target instanceof Element)) return;
				const { clientX, clientY } = fingers[0]!;
				const from = { x: clientX, y: clientY };
				hold = window.setTimeout(() => {
					const drag = onGrab(target, { clientX, clientY });
					touch = drag && { kind: "dragging", drag, from, moved: false };
				}, HOLD_MS);
				touch = { kind: "waiting", from };
			},
			{ passive: true, signal },
		);
		element.addEventListener(
			"touchmove",
			(event) => {
				if (touch === undefined) return;
				const fingers = fingersOn(event);
				const [finger] = fingers;
				if (touch.kind === "pinching") {
					// The browser is scrolling with these fingers already.
					if (!event.cancelable) {
						finish(false);
						return;
					}
					event.preventDefault();
					const next = pinchOf(fingers);
					onZoom(next.distance / touch.distance, touch.middle, next.middle);
					touch = { kind: "pinching", ...next };
					return;
				}
				const away = distance(pointOf(finger!), touch.from) > SLOP;
				if (touch.kind === "waiting") {
					if (away) finish(false);
					return;
				}
				event.preventDefault();
				touch.moved ||= away;
				if (touch.moved) touch.drag.move(finger!);
			},
			{ passive: false, signal },
		);
		element.addEventListener(
			"contextmenu",
			(event) => {
				if (touch?.kind === "dragging") event.preventDefault();
			},
			{ signal },
		);
		return () => {
			listening.abort();
			clearTimeout(hold);
			finish(false);
		};
	}, [ref, zooms]);
}
