// Palette slots in hand-out order: neighbours differ in hue, so the first few series of a chart read apart.
const SERIES_ORDER = [0, 3, 4, 1, 6, 2, 5, 7];

export function seriesColor(index: number): string {
	return `var(--series-${String(SERIES_ORDER[index % SERIES_ORDER.length])})`;
}
