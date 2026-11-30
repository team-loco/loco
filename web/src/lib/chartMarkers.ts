import { formatCount } from "@/lib/format";

// Labels of markers past this share of the plot sit left of their line.
const FLIP_SHARE = 0.75;

export interface MarkerSpot {
	/** The line's position in pixels. */
	x: number;
	label: string;
	/** The deployments the marker stands for. */
	count: number;
	/** What hovering the marker shows. */
	tip: string;
}

/** The label of a marker holding several deployments. */
export function deploysLabel(count: number): string {
	return `${formatCount(count)} ${count === 1 ? "deploy" : "deploys"}`;
}

/** Whether a marker's label sits left of its line. */
export function flipsLeft(x: number, left: number, right: number): boolean {
	return (x - left) / Math.max(1, right - left) > FLIP_SHARE;
}

/** Merges markers whose labels would overlap into one at the first line, labelled with their deployment count and tipped with each one's tip. */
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
		merged.push(spot);
		for (let next = merged.at(-1), prev = merged.at(-2); prev !== undefined && next !== undefined;) {
			if (extent(next).start >= extent(prev).end) break;
			const count = prev.count + next.count;
			merged.splice(-2, 2, { ...prev, count, label: deploysLabel(count), tip: `${prev.tip}\n\n${next.tip}` });
			next = merged.at(-1);
			prev = merged.at(-2);
		}
	}
	return merged;
}
