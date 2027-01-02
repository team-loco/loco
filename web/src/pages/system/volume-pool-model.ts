import type { VolumePool } from "@gen/loco/cluster/v1/cluster_pb";

/** Whether a pool or store has reached the share of its size that its alert fires at. */
export function nearlyFull(used: bigint, size: bigint, alertPercent: number): boolean {
	return size > 0n && used * 100n >= BigInt(alertPercent) * size;
}

/** Why a pool needs an operator, in words; empty when it does not. */
export function poolProblems(pool: VolumePool, alertPercent: number): string[] {
	if (pool.sizeBytes === 0n) return ["No pool"];
	return [
		...(nearlyFull(pool.usedBytes, pool.sizeBytes, alertPercent) ? ["Nearly full"] : []),
		...(pool.promisedBytes > pool.sizeBytes ? ["More promised than it holds"] : []),
	];
}

/** The parts of a pool's bar in percent of the larger of its size and its promises. */
export function poolShare(pool: VolumePool) {
	const size = Number(pool.sizeBytes);
	const scale = Math.max(size, Number(pool.promisedBytes));
	const percent = (bytes: number) => (scale === 0 ? 0 : (Math.min(bytes, scale) / scale) * 100);
	const reserve = Math.min(Number(pool.reserveBytes), size);
	return {
		used: percent(Number(pool.usedBytes)),
		promised: percent(Number(pool.promisedBytes)),
		reserveStart: percent(size - reserve),
		reserve: percent(reserve),
	};
}
