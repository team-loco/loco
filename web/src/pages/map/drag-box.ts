import { flushSync } from "react-dom";

import { join, type Area, type MapLayout, type Point } from "./geometry";
import type { Drag } from "./useDragPan";

/** The share of the pointer's distance past the map's edge that the map scrolls each frame. */
const SCROLL_RATE = 0.15;

const pointer = (event: { clientX: number; clientY: number }): Point => ({ x: event.clientX, y: event.clientY });

/** How far a value is outside a range. */
const outside = (value: number, low: number, high: number) => Math.min(0, value - low) + Math.max(0, value - high);

/**
 * Moves a box with the pointer. `show` draws the map with the box at a place, over an area; the area only grows
 * during a drag, and what is on screen stays where it is. Past the map's edge, the map scrolls.
 */
export function dragBox({
	press,
	from,
	area,
	zoom,
	scroller,
	canvas,
	layoutAt,
	show,
	drop,
	cancel,
}: {
	press: { clientX: number; clientY: number };
	from: Point;
	area: Area;
	zoom: number;
	scroller: HTMLElement;
	canvas: HTMLElement;
	/** The map with the box held at a place, or dropped there. */
	layoutAt: (at: Point, dropped: boolean) => MapLayout;
	show: (layout: MapLayout, area: Area) => void;
	drop: (layout: MapLayout, area: Area) => void;
	/** Puts the box back where the drag began. */
	cancel: () => void;
}): Drag {
	let drawn = area;
	let last = pointer(press);
	let moved = true;
	const view = (): Area => {
		const [frame, content] = [scroller.getBoundingClientRect(), canvas.getBoundingClientRect()];
		return {
			x: drawn.x + (frame.left + scroller.clientLeft - content.left) / zoom,
			y: drawn.y + (frame.top + scroller.clientTop - content.top) / zoom,
			width: scroller.clientWidth / zoom,
			height: scroller.clientHeight / zoom,
		};
	};
	const onMap = (at: Point): Point => {
		const content = canvas.getBoundingClientRect();
		return { x: drawn.x + (at.x - content.left) / zoom, y: drawn.y + (at.y - content.top) / zoom };
	};
	const start = onMap(last);
	const past = () => {
		const [seen, at] = [view(), onMap(last)];
		return { x: outside(at.x, seen.x, seen.x + seen.width), y: outside(at.y, seen.y, seen.y + seen.height) };
	};
	const redraw = (draw: typeof show, dropped: boolean) => {
		const [seen, at, beyond] = [view(), onMap(last), past()];
		const place = { x: from.x + at.x - beyond.x - start.x, y: from.y + at.y - beyond.y - start.y };
		if (!dropped) {
			seen.x += beyond.x * SCROLL_RATE;
			seen.y += beyond.y * SCROLL_RATE;
		}
		const layout = layoutAt(place, dropped);
		drawn = join(join(drawn, seen), layout);
		// eslint-disable-next-line @eslint-react/dom-no-flush-sync -- the scroll below needs the new area on the page in the same frame
		flushSync(() => {
			draw(layout, drawn);
		});
		scroller.scrollTo((seen.x - drawn.x) * zoom, (seen.y - drawn.y) * zoom);
	};
	const step = () => {
		const { x, y } = past();
		const scrolling = x !== 0 || y !== 0;
		if (moved || scrolling) redraw(show, false);
		moved = false;
		frame = requestAnimationFrame(step);
	};
	let frame = requestAnimationFrame(step);
	return {
		move: (event) => {
			last = pointer(event);
			moved = true;
		},
		end: (kept) => {
			cancelAnimationFrame(frame);
			if (kept) redraw(drop, true);
			else cancel();
		},
	};
}
