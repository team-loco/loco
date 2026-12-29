// Palette slots in hand-out order; neighbours differ in hue.
const SERIES_ORDER = [0, 3, 4, 1, 6, 2, 5, 7];

export function seriesColor(index: number): string {
	return `var(--series-${String(SERIES_ORDER[index % SERIES_ORDER.length])})`;
}

// FNV-1a over code points.
function preferredSlot(name: string): number {
	let hash = 1;
	for (const char of name) hash = Math.imul(hash ^ (char.codePointAt(0) ?? 0), 16777619);
	return (hash >>> 0) % SERIES_ORDER.length;
}

// A name takes its hashed slot; on a collision the later name in sorted order takes the next free slot.
export function seriesColors(names: string[]): Map<string, string> {
	const sorted = [...new Set(names)].toSorted();
	const slots = new Map<string, number>();
	const taken = new Set<number>();
	for (const name of sorted) {
		const slot = preferredSlot(name);
		if (taken.has(slot)) continue;
		taken.add(slot);
		slots.set(name, slot);
	}
	for (const name of sorted) {
		if (slots.has(name)) continue;
		let slot = preferredSlot(name);
		if (taken.size < SERIES_ORDER.length) {
			while (taken.has(slot)) slot = (slot + 1) % SERIES_ORDER.length;
			taken.add(slot);
		}
		slots.set(name, slot);
	}
	return new Map(sorted.map((name) => [name, seriesColor(slots.get(name)!)]));
}
