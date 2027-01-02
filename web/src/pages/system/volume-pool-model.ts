import type { ClusterVolumePool } from "@gen/loco/admin/v1/storage_pb";
import type { VolumePool } from "@gen/loco/cluster/v1/cluster_pb";

/** Why a pool needs an operator, in words; empty when it does not. */
export function poolProblems({ pool, nearFull, overpromised }: ClusterVolumePool): string[] {
	if (pool === undefined || pool.sizeBytes === 0n) return ["No pool"];
	return [...(nearFull ? ["Nearly full"] : []), ...(overpromised ? ["Promised into the reserve"] : [])];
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
