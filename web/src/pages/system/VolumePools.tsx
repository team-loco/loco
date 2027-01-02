import type { ClusterVolumePool } from "@gen/loco/admin/v1/storage_pb";
import type { VolumePool } from "@gen/loco/cluster/v1/cluster_pb";

import { Badge } from "@/components/design/Badge";
import { Pager } from "@/components/design/Pager";
import { formatBinary } from "@/lib/bucket";
import { usePagedRows } from "@/lib/paging";
import { cn } from "@/lib/utils";

import { Fact } from "./shared";
import { poolProblems, poolShare } from "./volume-pool-model";

const POOL_PAGE_SIZES = [10] as const;

/** The storage pool of each server, which volumes take space from. */
export function VolumePools({ pools }: { pools: ClusterVolumePool[] }) {
	const paged = usePagedRows(pools, POOL_PAGE_SIZES);
	return (
		<>
			<ul aria-label="Server pools" className="m-0 list-none divide-y divide-line border-t border-line p-0">
				{paged.rows.map((reported) => (
					<li key={`${reported.pool?.server}/${reported.pool?.name}`} className="flex flex-col gap-2.5 px-5 py-4">
						<PoolRow reported={reported} />
					</li>
				))}
			</ul>
			{pools.length > POOL_PAGE_SIZES[0] && <Pager {...paged.pager} {...paged.ends} />}
		</>
	);
}

const RESERVE_HATCH = "bg-[repeating-linear-gradient(135deg,var(--fg4)_0_2px,transparent_2px_5px)]";

/** A value with the mark that shows it in the pool's bar. */
function Keyed({ swatch, children }: { swatch: string; children: string }) {
	return (
		<span className="flex items-center gap-1.5">
			<span aria-hidden="true" className={cn("size-2.5 rounded-[2px]", swatch)} />
			{children}
		</span>
	);
}

function PoolRow({ reported }: { reported: ClusterVolumePool }) {
	const { pool } = reported;
	if (pool === undefined) return null;
	const problems = poolProblems(reported);
	const warn = problems.length > 0;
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
					No pool is reported: it hasn’t been made, or OpenEBS LVM is older than 1.8.0. No volume fits on this server.
				</p>
			) : (
				<>
					<PoolBar pool={pool} warn={warn} />
					<dl className="m-0 flex flex-wrap gap-x-8 gap-y-2">
						<Fact label="Size">{formatBinary(Number(pool.sizeBytes))}</Fact>
						<Fact label="Promised to volumes">
							<Keyed swatch={warn ? "bg-warn-bg" : "bg-line2"}>{formatBinary(Number(pool.promisedBytes))}</Keyed>
						</Fact>
						<Fact label="Used">
							<Keyed swatch={warn ? "bg-warn-fg" : "bg-fg3"}>{formatBinary(Number(pool.usedBytes))}</Keyed>
						</Fact>
						<Fact label="Reserved">
							<Keyed swatch={RESERVE_HATCH}>{formatBinary(Number(pool.reserveBytes))}</Keyed>
						</Fact>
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
				className={cn("absolute inset-y-0 border-l-2 border-foreground", RESERVE_HATCH)}
				style={{ left: width(share.reserveStart), width: width(share.reserve) }}
			/>
		</div>
	);
}
