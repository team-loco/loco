/** The core's layers, oldest first: each level is the lowest of its reading and every later one. */
export function coreLevels(readings: readonly number[]): number[] {
	return readings.map((_, i) => Math.min(...readings.slice(i)));
}

/** The index of the level closest to `value`, the later of two as close. */
export function nearestLevel(levels: readonly number[], value: number): number {
	let best = 0;
	for (let i = 1; i < levels.length; i++) {
		if (Math.abs(levels[i]! - value) <= Math.abs(levels[best]! - value)) best = i;
	}
	return best;
}
