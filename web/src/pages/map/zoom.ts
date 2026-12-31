import { flushSync } from "react-dom";

import type { Point } from "./geometry";

/** The smallest the zoom buttons reach; Fit goes below it to show everything. */
const MIN_ZOOM = 0.3;
const MAX_ZOOM = 1.5;

/** The zoom asked for, within what the map allows. Below the smallest, as after Fit, zooming out stays put. */
export function allowedZoom(from: number, to: number): number {
	return Math.max(Math.min(MIN_ZOOM, from), Math.min(MAX_ZOOM, to));
}

const centreOf = (element: Element): Point => {
	const { x, y, width, height } = element.getBoundingClientRect();
	return { x: x + width / 2, y: y + height / 2 };
};

/** Draws the map at another zoom, with what was at `from` on screen at `to`: by default the frame's centre stays. */
export function zoomAround(scroller: Element, canvas: Element, show: () => void, from?: Point, to = from) {
	const before = canvas.getBoundingClientRect();
	const start = from ?? centreOf(scroller);
	const share = { x: (start.x - before.x) / before.width, y: (start.y - before.y) / before.height };
	// eslint-disable-next-line @eslint-react/dom-no-flush-sync -- the scroll below needs the new zoom on the page in the same frame
	flushSync(show);
	const after = canvas.getBoundingClientRect();
	const end = to ?? centreOf(scroller);
	scroller.scrollBy(after.x + share.x * after.width - end.x, after.y + share.y * after.height - end.y);
}
