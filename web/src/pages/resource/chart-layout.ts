import { flipsLeft } from "@/lib/chartMarkers";

const HEADROOM = 1.06;
const LIMIT_HEADROOM = 1.25;
const MARKER_GAP_PX = 4;
const MARKER_PAD_PX = 5;
const MIN_LABEL_CHARS = 3;

/** Keep the limit at 80% of the plot unless the data needs more room. */
export function chartMax(peak: number, limit: number, historicalLimit: number): number {
	return Math.max(1e-9, Math.max(peak, historicalLimit) * HEADROOM, limit * LIMIT_HEADROOM);
}

export interface PlacedMarker {
	x: number;
	label: string;
	/** The label sits left of its line. */
	flip: boolean;
	/** Where the label's text starts. */
	textX: number;
}

/** Shortens a label to fit `room` pixels, or returns undefined when not even a few characters fit. */
export function fitLabel(label: string, room: number, charPx: number): string | undefined {
	const chars = Math.floor(room / charPx);
	if (chars >= label.length) return label;
	if (chars < MIN_LABEL_CHARS) return undefined;
	return `${label.slice(0, chars - 1)}…`;
}

/**
 * Lays marker labels along the top of the plot, left to right. A label runs right from its line, or left of it
 * past three quarters of the width, and shrinks so it never crosses the next line or the label before it.
 */
export function placeMarkers<T extends { x: number; label: string }>(
	markers: readonly T[],
	left: number,
	right: number,
	charPx: number,
): (T & PlacedMarker)[] {
	const sorted = markers.toSorted((a, b) => a.x - b.x);
	const placed: (T & PlacedMarker)[] = [];
	let taken = left;
	sorted.forEach((m, i) => {
		const next = sorted[i + 1]?.x ?? right;
		const flip = flipsLeft(m.x, left, right);
		const start = flip ? Math.max(taken, (sorted[i - 1]?.x ?? left) + MARKER_GAP_PX) : m.x + MARKER_PAD_PX;
		const end = flip ? m.x - MARKER_PAD_PX : Math.min(right, next - MARKER_GAP_PX);
		const label = fitLabel(m.label, end - start, charPx);
		if (label === undefined) return;
		const width = label.length * charPx;
		const textX = flip ? end - width : start;
		placed.push({ ...m, label, flip, textX });
		taken = Math.max(taken, textX + width);
	});
	return placed;
}

/** Where the limit's label starts: the first spot from `start` onward where no marker line crosses it. */
export function limitLabelX(start: number, width: number, lines: readonly number[], right: number): number {
	const crossed = (x: number) => lines.some((line) => line >= x - MARKER_GAP_PX && line <= x + width + MARKER_GAP_PX);
	const candidates = [start, ...lines.toSorted((a, b) => a - b).map((line) => line + MARKER_PAD_PX)];
	return candidates.find((x) => x >= start && x + width <= right && !crossed(x)) ?? start;
}
