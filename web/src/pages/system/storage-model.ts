import { StorageProblemType, type StorageProblem } from "@gen/loco/admin/v1/storage_pb";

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
