import { useState } from "react";

// Palette slots in hand-out order; neighbours differ in hue.
const SERIES_ORDER = [0, 3, 4, 1, 6, 2, 5, 7];

export function seriesColor(index: number): string {
	return `var(--series-${String(SERIES_ORDER[index % SERIES_ORDER.length])})`;
}

// Keeps every slot in `prev`; each new name, in sorted order, takes the lowest free slot, and past eight the slots repeat.
export function assignSlots(prev: ReadonlyMap<string, number>, names: string[]): Map<string, number> {
	const slots = new Map(prev);
	for (const name of [...new Set(names)].toSorted()) {
		if (slots.has(name)) continue;
		const used = new Set(slots.values());
		const free = SERIES_ORDER.findIndex((_, slot) => !used.has(slot));
		slots.set(name, free === -1 ? slots.size % SERIES_ORDER.length : free);
	}
	return slots;
}

// A name keeps its color for as long as the calling view is mounted, including while it is absent from `names`.
export function useSeriesColors(names: string[]): Map<string, string> {
	const [kept, setKept] = useState<ReadonlyMap<string, number>>(() => new Map());
	const slots = assignSlots(kept, names);
	if (slots.size !== kept.size) setKept(slots);
	return new Map([...slots].map(([name, slot]) => [name, seriesColor(slot)]));
}
