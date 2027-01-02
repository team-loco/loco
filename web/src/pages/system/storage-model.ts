import { StorageProblemType, type StorageProblem } from "@gen/loco/admin/v1/storage_pb";

import { DOCS_URL } from "@/pages/splash/links";

interface ProblemStyle {
	/** The name in the problem column and filter. */
	label: string;
	/** The value of the filter in the address. */
	slug: string;
	/** The alert whose section of the operations docs explains the problem. */
	alert: string;
	/** What an operator does about it. */
	advice: string;
}

export const PROBLEMS: Record<Exclude<StorageProblemType, StorageProblemType.UNSPECIFIED>, ProblemStyle> = {
	[StorageProblemType.VOLUME_LOST]: {
		label: "Disk lost",
		slug: "lost",
		alert: "VolumeLost",
		advice:
			"The disk and its files are gone from the cluster. If the volume has a backup, its owner can restore it " +
			"into a new volume and attach that one.",
	},
	[StorageProblemType.VOLUME_NOT_CREATED]: {
		label: "Disk not created",
		slug: "not-created",
		alert: "VolumeNotCreated",
		advice: "Read the cause, then check that the cluster has room for the disk and that its storage driver runs.",
	},
	[StorageProblemType.VOLUME_NOT_UPDATED]: {
		label: "Disk not updated",
		slug: "not-updated",
		alert: "VolumeNotUpdated",
		advice:
			"The disk still works. A disk that can't grow usually has no room left on its server. Free space there, " +
			"or ask the owner to set the old size again.",
	},
	[StorageProblemType.VOLUME_UNREACHABLE]: {
		label: "No server can run it",
		slug: "unreachable",
		alert: "VolumeUnreachable",
		advice:
			"Bring back the server that holds the disk, or make room on it. If it is gone for good, the owner can " +
			"restore a backup into a new volume.",
	},
	[StorageProblemType.RESTORE_FAILED]: {
		label: "Restore failed",
		slug: "restore-failed",
		alert: "VolumeRestoreFailing",
		advice: "Loco tries again on its own. If it keeps failing, check the cluster's backup bucket and its credentials.",
	},
	[StorageProblemType.BACKUP_FAILED]: {
		label: "Backup failed",
		slug: "backup-failed",
		alert: "VolumeBackupFailing",
		advice: "Loco tries again on its own. If it keeps failing, check the cluster's backup bucket and its credentials.",
	},
	[StorageProblemType.BACKUP_OVERDUE]: {
		label: "Backup overdue",
		slug: "backup-overdue",
		alert: "VolumeBackupOverdue",
		advice: "Check that the cluster's agent and controller run and that its backup storage is set up.",
	},
	[StorageProblemType.BUCKET_NOT_READY]: {
		label: "Bucket not set up",
		slug: "bucket-not-ready",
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

export function problemType(slug: string): StorageProblemType | undefined {
	return PROBLEM_TYPES.find((type) => PROBLEMS[type].slug === slug);
}

export function problemDocs(alert: string): string {
	return `${DOCS_URL}/operations/alerts/#${alert.toLowerCase()}`;
}

/** Names one problem of one volume or bucket across refreshes of the list. */
export function problemKey(p: StorageProblem): string {
	return `${p.resourceId}.${p.environmentId}.${p.clusterId}.${p.type.toString()}`;
}
