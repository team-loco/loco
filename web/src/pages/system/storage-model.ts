import {
	ClusterStorageWarningType,
	StorageProblemType,
	type ClusterStorage,
	type StorageProblem,
} from "@gen/loco/admin/v1/storage_pb";

import { pluralize } from "@/lib/format";
import { maybeTsMs } from "@/lib/time";
import { DOCS_URL } from "@/pages/splash/links";

interface ProblemStyle {
	/** The name in the problem column and filter. */
	label: string;
	/** The alert whose section of the operations docs explains the problem, and the value of the filter in the address. */
	alert: string;
	/** What an operator does about it. */
	advice: string;
}

export const PROBLEMS: Record<Exclude<StorageProblemType, StorageProblemType.UNSPECIFIED>, ProblemStyle> = {
	[StorageProblemType.VOLUME_LOST]: {
		label: "Disk lost",
		alert: "VolumeLost",
		advice:
			"The disk and its files are gone from the cluster. If the volume has a backup, its owner can restore it " +
			"into a new volume and attach that one.",
	},
	[StorageProblemType.VOLUME_NOT_CREATED]: {
		label: "Disk not created",
		alert: "VolumeNotCreated",
		advice: "Read the cause, then check that the cluster has room for the disk and that its storage driver runs.",
	},
	[StorageProblemType.VOLUME_NOT_UPDATED]: {
		label: "Disk not updated",
		alert: "VolumeNotUpdated",
		advice:
			"The disk still works. A disk that can't grow usually has no room left on its server. Free space there, " +
			"or ask the owner to set the old size again.",
	},
	[StorageProblemType.VOLUME_UNREACHABLE]: {
		label: "No server can run it",
		alert: "VolumeUnreachable",
		advice:
			"Bring back the server that holds the disk, or make room on it. If it is gone for good, the owner can " +
			"restore a backup into a new volume.",
	},
	[StorageProblemType.RESTORE_FAILED]: {
		label: "Restore failed",
		alert: "VolumeRestoreFailing",
		advice: "Loco tries again on its own. If it keeps failing, check the cluster's backup bucket and its credentials.",
	},
	[StorageProblemType.BACKUP_FAILED]: {
		label: "Backup failed",
		alert: "VolumeBackupFailing",
		advice:
			"Loco tries again on its own. If it keeps failing, check the cluster's backup bucket and its credentials. " +
			"If the cause names temporary disks left behind, look at the claims, snapshots and jobs in the " +
			"loco-volume-copies namespace. The volume can't grow until they are gone.",
	},
	[StorageProblemType.BACKUP_OVERDUE]: {
		label: "Backup overdue",
		alert: "VolumeBackupOverdue",
		advice: "Check that the cluster's agent and controller run and that its backup storage is set up.",
	},
	[StorageProblemType.BUCKET_NOT_READY]: {
		label: "Bucket not set up",
		alert: "BucketNotReady",
		advice: "Read the cause, then check that the cluster's object store runs and can reach its disks.",
	},
};

export const PROBLEM_TYPES = Object.values(StorageProblemType).filter(
	(type): type is keyof typeof PROBLEMS => typeof type === "number" && type in PROBLEMS,
);

export function problemStyle(type: StorageProblemType): ProblemStyle | undefined {
	return type === StorageProblemType.UNSPECIFIED ? undefined : PROBLEMS[type];
}

export function problemType(alert: string): StorageProblemType | undefined {
	return PROBLEM_TYPES.find((type) => PROBLEMS[type].alert === alert);
}

export function problemDocs(alert: string): string {
	return `${DOCS_URL}/operations/alerts/#${alert.toLowerCase()}`;
}

/** Names one problem of one volume or bucket across refreshes of the list. */
export function problemKey(p: StorageProblem): string {
	return `${p.resourceId}.${p.environmentId}.${p.clusterId}.${p.type.toString()}`;
}

type WarningType = Exclude<ClusterStorageWarningType, ClusterStorageWarningType.UNSPECIFIED>;

const POOL_WARNINGS: Partial<Record<ClusterStorageWarningType, (count: number) => string>> = {
	[ClusterStorageWarningType.POOL_NEAR_FULL]: (count) => `${pluralize(count, "pool")} nearly full`,
	[ClusterStorageWarningType.POOL_OVERPROMISED]: (count) =>
		count === 1 ? "1 pool promised into its reserve" : `${pluralize(count, "pool")} promised into their reserve`,
	[ClusterStorageWarningType.POOL_MISSING]: (count) =>
		count === 0 ? "No pools" : `${pluralize(count, "server")} without a pool`,
};

const CLUSTER_WARNINGS: Partial<Record<ClusterStorageWarningType, string>> = {
	[ClusterStorageWarningType.BACKUPS_OFF]: "Backups off",
	[ClusterStorageWarningType.OBJECT_STORE_DOWN]: "Object store down",
	[ClusterStorageWarningType.OBJECT_STORE_DEGRADED]: "Object store degraded",
	[ClusterStorageWarningType.OBJECT_STORE_NEAR_FULL]: "Object store nearly full",
};

const NO_METRICS = "Store metrics unavailable";

/** What is wrong with a cluster's storage itself, in words. */
export function clusterWarnings(cluster: ClusterStorage, metricsUnavailable: boolean): string[] {
	const words = cluster.warnings.flatMap(
		({ type, count }) => POOL_WARNINGS[type]?.(count) ?? CLUSTER_WARNINGS[type] ?? [],
	);
	return metricsUnavailable && cluster.objectStore !== undefined ? [...words, NO_METRICS] : words;
}

/** The warnings of every cluster together: servers for the pools, clusters for the rest. */
export function fleetWarnings(clusters: ClusterStorage[], metricsUnavailable: boolean): string[] {
	const totals = new Map<WarningType, { clusters: number; count: number }>();
	for (const { type, count } of clusters.flatMap((c) => c.warnings)) {
		if (type === ClusterStorageWarningType.UNSPECIFIED) continue;
		const total = totals.get(type) ?? { clusters: 0, count: 0 };
		totals.set(type, { clusters: total.clusters + 1, count: total.count + count });
	}
	const words = [...totals].flatMap(([type, total]) => {
		const pools = POOL_WARNINGS[type]?.(total.count);
		if (pools !== undefined) return pools;
		const word = CLUSTER_WARNINGS[type];
		return word === undefined ? [] : `${word} on ${pluralize(total.clusters, "cluster")}`;
	});
	const storeUnread = metricsUnavailable && clusters.some((c) => c.objectStore !== undefined);
	return storeUnread ? [...words, NO_METRICS] : words;
}

// Loco counts each cluster once a minute.
const STALE_COUNT_MS = 3 * 60_000;

/** Whether the cluster's last count was more than three minutes old when the answer arrived at `answeredAt`. */
export function countIsStale(cluster: ClusterStorage, answeredAt: number): boolean {
	const counted = maybeTsMs(cluster.countedAt);
	return counted !== undefined && answeredAt - counted > STALE_COUNT_MS;
}

/** The earliest of the clusters' last counts; undefined while none is counted. */
export function oldestCount(clusters: ClusterStorage[]): ClusterStorage["countedAt"] {
	return clusters
		.flatMap((c) => c.countedAt ?? [])
		.toSorted((a, b) => Number(a.seconds - b.seconds))
		.at(0);
}
