import type { Timestamp } from "@bufbuild/protobuf/wkt";
import type { ClusterStorage } from "@gen/loco/admin/v1/storage_pb";
import { ObjectStoreState, StorageProblemType } from "@gen/loco/admin/v1/storage_pb";
import { Link } from "react-router";

import { formatBinary } from "@/lib/bucket";
import { formatCount, pluralize } from "@/lib/format";
import { storageProblemsPath } from "@/lib/system";
import { cn } from "@/lib/utils";

import { SystemTime } from "./shared";
import { PROBLEMS } from "./storage-model";

export function ProblemLink({ to, children }: { to: string; children: string }) {
	return (
		<Link to={to} className="text-warn-fg underline decoration-line2 underline-offset-4 hover:decoration-current">
			{children}
		</Link>
	);
}

/** Whether the cluster backs up its volumes, with the failing and overdue ones linking to their list. */
export function Backups({ cluster }: { cluster: ClusterStorage }) {
	if (!cluster.volumesEnabled) return <span className="text-fg3">—</span>;
	const failing = Number(cluster.failingBackupCount);
	const overdue = Number(cluster.overdueBackupCount);
	const link = (type: keyof typeof PROBLEMS) =>
		storageProblemsPath({ cluster: cluster.clusterId, problem: PROBLEMS[type].alert });
	return (
		<span className="flex flex-wrap items-center gap-x-3 gap-y-1">
			<span className={cluster.backupsEnabled ? "" : "text-fg3"}>{cluster.backupsEnabled ? "On" : "Off"}</span>
			{failing > 0 && (
				<ProblemLink to={link(StorageProblemType.BACKUP_FAILED)}>{`${formatCount(failing)} failing`}</ProblemLink>
			)}
			{overdue > 0 && (
				<ProblemLink to={link(StorageProblemType.BACKUP_OVERDUE)}>{`${formatCount(overdue)} overdue`}</ProblemLink>
			)}
		</span>
	);
}

/** What is wrong with storage itself, one line each. */
export function Warnings({ words }: { words: string[] }) {
	if (words.length === 0) return null;
	return (
		<ul aria-label="Storage warnings" className="m-0 list-none p-0 text-[12px] whitespace-normal text-warn-fg">
			{words.map((word) => (
				<li key={word}>{word}</li>
			))}
		</ul>
	);
}

/** When the volumes, buckets and problems were counted; nothing before the first count. */
export function CountedAt({ ts, stacked = false }: { ts: Timestamp | undefined; stacked?: boolean }) {
	if (ts === undefined) return null;
	return (
		<span className={cn("text-[12.5px] text-fg3", stacked && "flex flex-col text-[12px]")}>
			<span>Counted </span>
			<SystemTime ts={ts} />
		</span>
	);
}

/** When a cluster that stopped reporting was last heard from. */
export function SilentSince({ ts }: { ts: Timestamp }) {
	return (
		<span className="flex flex-col text-[12px] text-warn-fg">
			<span>Last heard from</span>
			<SystemTime ts={ts} />
		</span>
	);
}

/** Whether the cluster's object store works, how full it is and what it is missing. */
export function ObjectStoreSummary({ cluster, unavailable }: { cluster: ClusterStorage; unavailable: boolean }) {
	const store = cluster.objectStore;
	if (store === undefined) return <span className="text-fg3">None</span>;
	if (unavailable) return <span className="text-warn-fg">Metrics unavailable</span>;
	const { sizeBytes, usedBytes, state, nearFull, readyPodCount, desiredPodCount } = store;
	const sized = sizeBytes !== undefined && usedBytes !== undefined;
	const nothingKnown = state === ObjectStoreState.UNSPECIFIED || (state === ObjectStoreState.OK && !sized);
	if (nothingKnown) {
		return <span className="text-fg3">No metrics</span>;
	}
	const offline = store.offlineDiskCount ?? 0;
	return (
		<span className="flex flex-wrap items-center gap-x-3 gap-y-1">
			{state === ObjectStoreState.DOWN && <span className="text-warn-fg">Down</span>}
			{state === ObjectStoreState.DEGRADED && <span className="text-warn-fg">Degraded</span>}
			{sized && (
				<span className={nearFull ? "text-warn-fg" : ""}>
					{formatBinary(Number(usedBytes))} of {formatBinary(Number(sizeBytes))} used
				</span>
			)}
			{nearFull && <span className="text-warn-fg">Nearly full</span>}
			{readyPodCount < desiredPodCount && (
				<span className="text-warn-fg">
					{readyPodCount} of {pluralize(desiredPodCount, "pod")} ready
				</span>
			)}
			{offline > 0 && <span className="text-warn-fg">{pluralize(offline, "disk")} offline</span>}
		</span>
	);
}
