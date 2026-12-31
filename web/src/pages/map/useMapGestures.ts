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

function pinchOf(touches: TouchList) {
	const [a, b] = [pointOf(touches[0]!), pointOf(touches[1]!)];
	return { distance: distance(a, b), middle: { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 } };
}

/**
 * Zooms on a pinch and on a wheel turned with Ctrl or Cmd, and moves a box a finger held. Every other wheel and
 * swipe stays the browser's, which scrolls the map and then the page.
 */
export function useMapGestures(
	ref: RefObject<HTMLElement | null>,
	{
		zoomBy,
		grab,
	}: {
		/** Zooms by a factor, with what was at `from` on screen at `to`. */
		zoomBy: (factor: number, from: Point, to: Point) => void;
		grab: Grab;
	},
) {
	const onZoom = useEffectEvent(zoomBy);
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
		element.addEventListener(
			"wheel",
			(event) => {
				if (!event.ctrlKey && !event.metaKey) return;
				event.preventDefault();
				const turned = -event.deltaY * (event.ctrlKey ? PINCH_RATE : WHEEL_RATE);
				const at = pointOf(event);
				onZoom(Math.exp(Math.max(-WHEEL_MAX, Math.min(WHEEL_MAX, turned))), at, at);
			},
			{ passive: false, signal },
		);
		element.addEventListener(
			"touchstart",
			({ touches, target }) => {
				const alone = touches.length === 1;
				if (touch?.kind === "dragging" && !alone) return;
				// The end of a touch goes unheard when its box went away.
				finish(false);
				if (touches.length === 2) touch = { kind: "pinching", ...pinchOf(touches) };
				if (!alone || !(target instanceof Element)) return;
				const { clientX, clientY } = touches[0]!;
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
				const [finger] = event.touches;
				if (touch.kind === "pinching") {
					event.preventDefault();
					const next = pinchOf(event.touches);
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
			"touchend",
			(event) => {
				// Otherwise the browser clicks the box that was let go.
				if (touch?.kind === "dragging") event.preventDefault();
				finish(true);
			},
			{ passive: false, signal },
		);
		element.addEventListener(
			"touchcancel",
			() => {
				finish(false);
			},
			{ signal },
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
	}, [ref]);
}
