/**
 * How much of what the volume held at each reading it still holds at the last one: the layers of its
 * core, oldest first, each level the lowest of the reading and every later one.
 */
export function coreLevels(readings: readonly number[]): number[] {
	const levels: number[] = [];
	let lowest = Infinity;
	for (let i = readings.length - 1; i >= 0; i--) {
		lowest = Math.min(lowest, readings[i]!);
		levels.push(lowest);
	}
	return levels.toReversed();
}

/** The index of the level closest to `value`, the later of two as close. */
export function nearestLevel(levels: readonly number[], value: number): number {
	let best = 0;
	for (let i = 1; i < levels.length; i++) {
		if (Math.abs(levels[i]! - value) <= Math.abs(levels[best]! - value)) best = i;
	}
	return best;
}
