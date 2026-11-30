import { formatCount } from "@/lib/format";

// Labels of markers past this share of the plot sit left of their line.
const FLIP_SHARE = 0.75;

export interface MarkerSpot {
	/** The line's position in pixels. */
	x: number;
	label: string;
	/** The deployments the marker stands for. */
	count: number;
}

/** The label of a marker holding several deployments. */
export function deploysLabel(count: number): string {
	return `${formatCount(count)} deploys`;
}

/** Whether a marker's label sits left of its line. */
export function flipsLeft(x: number, left: number, right: number): boolean {
	return (x - left) / Math.max(1, right - left) > FLIP_SHARE;
}

/** Merges markers whose labels would overlap into one at the first line, labelled with their deployment count. */
export function mergeMarkers<T extends MarkerSpot>(
	spots: readonly T[],
	left: number,
	right: number,
	label: { charPx: number; pad: number; offset: number },
): T[] {
	const extent = (s: MarkerSpot) => {
		const width = s.label.length * label.charPx + label.pad * 2;
		const start = flipsLeft(s.x, left, right) ? s.x - width - label.offset : s.x + label.offset;
		return { start, end: start + width };
	};
	const merged: T[] = [];
	for (const spot of spots.toSorted((a, b) => a.x - b.x)) {
		const last = merged.at(-1);
		if (last === undefined || extent(spot).start >= extent(last).end) {
			merged.push(spot);
			continue;
		}
		const count = last.count + spot.count;
		merged[merged.length - 1] = { ...last, count, label: deploysLabel(count) };
	}
	return merged;
}
