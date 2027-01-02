import type { VolumePool } from "@gen/loco/cluster/v1/cluster_pb";

import { Badge } from "@/components/design/Badge";
import { formatBinary } from "@/lib/bucket";
import { cn } from "@/lib/utils";

import { Fact } from "./shared";
import { poolProblems, poolShare } from "./volume-pool-model";

/** The storage pool of each server, which volumes take space from. */
export function VolumePools({ pools, alertPercent }: { pools: VolumePool[]; alertPercent: number }) {
	return (
		<ul aria-label="Server pools" className="m-0 list-none divide-y divide-line border-t border-line p-0">
			{pools.map((pool) => (
				<li key={`${pool.server}/${pool.name}`} className="flex flex-col gap-2.5 px-5 py-4">
					<PoolRow pool={pool} alertPercent={alertPercent} />
				</li>
			))}
		</ul>
	);
}

function PoolRow({ pool, alertPercent }: { pool: VolumePool; alertPercent: number }) {
	const problems = poolProblems(pool, alertPercent);
	return (
		<>
			<div className="flex flex-wrap items-center gap-x-3 gap-y-1">
				<span className="font-mono text-[13px]">{pool.server}</span>
				<span className="font-mono text-[12px] text-fg3">{pool.name}</span>
				{problems.map((problem) => (
					<Badge key={problem} tone="warn" size="sm">
						{problem}
					</Badge>
				))}
			</div>
			{pool.sizeBytes === 0n ? (
				<p className="m-0 text-[13px] text-fg2">
					The pool hasn’t been made. No volume fits on this server until an operator makes it.
				</p>
			) : (
				<>
					<PoolBar pool={pool} warn={problems.length > 0} />
					<dl className="m-0 flex flex-wrap gap-x-8 gap-y-2">
						<Fact label="Size">{formatBinary(Number(pool.sizeBytes))}</Fact>
						<Fact label="Promised to volumes">{formatBinary(Number(pool.promisedBytes))}</Fact>
						<Fact label="Used">{formatBinary(Number(pool.usedBytes))}</Fact>
						<Fact label="Reserved">{formatBinary(Number(pool.reserveBytes))}</Fact>
					</dl>
				</>
			)}
		</>
	);
}

/** Used space filled, promised space lighter behind it, and the reserve hatched at the end of the pool. */
function PoolBar({ pool, warn }: { pool: VolumePool; warn: boolean }) {
	const share = poolShare(pool);
	const width = (value: number) => `${value.toString()}%`;
	return (
		<div aria-hidden="true" className="relative h-2 overflow-hidden rounded-sm bg-bg3">
			<div
				className={cn("absolute inset-y-0 left-0", warn ? "bg-warn-bg" : "bg-line2")}
				style={{ width: width(share.promised) }}
			/>
			<div
				className={cn("absolute inset-y-0 left-0", warn ? "bg-warn-fg" : "bg-fg3")}
				style={{ width: width(share.used) }}
			/>
			<div
				data-slot="pool-reserve"
				className="absolute inset-y-0 border-l-2 border-foreground bg-[repeating-linear-gradient(135deg,var(--fg4)_0_2px,transparent_2px_5px)]"
				style={{ left: width(share.reserveStart), width: width(share.reserve) }}
			/>
		</div>
	);
}
