const HEADROOM = 1.06;
const LIMIT_HEADROOM = 1.25;
const MARKER_GAP_PX = 4;
const MARKER_PAD_PX = 5;

/** Keep the limit at 80% of the plot unless the data needs more room. */
export function chartMax(peak: number, limit: number, historicalLimit: number): number {
	return Math.max(1e-9, Math.max(peak, historicalLimit) * HEADROOM, limit * LIMIT_HEADROOM);
}

/** Where the limit's label starts: the first spot from `start` onward where no marker line crosses it. */
export function limitLabelX(start: number, width: number, lines: readonly number[], right: number): number {
	const crossed = (x: number) => lines.some((line) => line >= x - MARKER_GAP_PX && line <= x + width + MARKER_GAP_PX);
	const candidates = [start, ...lines.toSorted((a, b) => a - b).map((line) => line + MARKER_PAD_PX)];
	return candidates.find((x) => x >= start && x + width <= right && !crossed(x)) ?? start;
}
