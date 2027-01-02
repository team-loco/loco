import type { ClusterStorage } from "@gen/loco/admin/v1/storage_pb";
import { StorageProblemType } from "@gen/loco/admin/v1/storage_pb";
import { Link } from "react-router";

import { formatBinary } from "@/lib/bucket";
import { formatCount, pluralize } from "@/lib/format";
import { storageProblemsPath } from "@/lib/system";

import { PROBLEMS } from "./storage-model";
import { nearlyFull } from "./volume-pool-model";

export function ProblemLink({ to, children }: { to: string; children: string }) {
	return (
		<Link
			to={to}
			className="text-warn-fg underline decoration-line2 underline-offset-4 hover:decoration-current"
			onClick={(event) => {
				event.stopPropagation();
			}}
		>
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
		storageProblemsPath({ cluster: cluster.clusterId, problem: PROBLEMS[type].slug });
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

/** How full the cluster's object store is and which of its disks it cannot reach. */
export function ObjectStoreState({
	cluster,
	unavailable,
	alertPercent,
}: {
	cluster: ClusterStorage;
	unavailable: boolean;
	alertPercent: number;
}) {
	const store = cluster.objectStore;
	if (store === undefined) return <span className="text-fg3">None</span>;
	if (unavailable) return <span className="text-warn-fg">Metrics unavailable</span>;
	const { sizeBytes, usedBytes, offlineDiskCount } = store;
	if (sizeBytes === undefined || usedBytes === undefined) return <span className="text-fg3">No metrics</span>;
	const offline = offlineDiskCount ?? 0;
	const full = nearlyFull(usedBytes, sizeBytes, alertPercent);
	return (
		<span className="flex flex-wrap items-center gap-x-3 gap-y-1">
			<span className={full ? "text-warn-fg" : ""}>
				{formatBinary(Number(usedBytes))} of {formatBinary(Number(sizeBytes))} used
			</span>
			{full && <span className="text-warn-fg">Nearly full</span>}
			{offline > 0 && <span className="text-warn-fg">{pluralize(offline, "disk")} offline</span>}
		</span>
	);
}
