import { useQuery } from "@connectrpc/connect-query";
import { listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	RegionAvailability,
	type ListVolumeBackupsResponse,
	type RegionInfo,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import type { VolumeBackup, VolumeSpec } from "@gen/loco/deployment/v1/volume_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { PartialError } from "@/components/design/ErrorState";
import { Notice } from "@/components/design/Notice";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { BACKUPS_REFRESH_MS, useVolumeBackups } from "@/hooks/useVolumeBackups";
import { formatBinary } from "@/lib/bucket";
import { reportsNoBackups, volumeRegionNote } from "@/lib/volume";
import { formatDateTime, maybeTsMs, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { RestoreBackupDialog } from "./RestoreBackupDialog";

function madeAt(backup: VolumeBackup, pref: TimePreferences): string {
	return formatDateTime(maybeTsMs(backup.createdAt) ?? 0, false, false, pref);
}

/** What the list can't show on its own: why it is empty, or that it won't grow. */
function listNote(response: ListVolumeBackupsResponse, offline: boolean): string | null {
	const { enabled, backups: report } = response;
	const noneMade = "This region makes no backups.";
	if (report === undefined) {
		return reportsNoBackups(response)
			? noneMade
			: "The region hasn't reported yet, so this volume's backups aren't known.";
	}
	const empty = report.backups.length === 0;
	if (!enabled) return empty ? noneMade : "This region makes no new backups.";
	if (offline) return null;
	if (report.runningSince !== undefined) return "A backup is being made.";
	return empty && report.failure === undefined
		? "No backups yet. Loco makes the first one within a day after a service or job first uses the volume."
		: null;
}

function columns(
	pref: TimePreferences,
	blocked: string | undefined,
	onRestore: (backup: VolumeBackup) => void,
): DataColumn<VolumeBackup>[] {
	return [
		{
			id: "made",
			header: "Made",
			size: 220,
			minSize: 140,
			enableHiding: false,
			enableSorting: false,
			meta: { grow: true },
			cell: ({ row: { original: backup } }) => madeAt(backup, pref),
		},
		{
			id: "size",
			header: "Size",
			size: 120,
			minSize: 90,
			enableHiding: false,
			enableSorting: false,
			cell: ({ row: { original: backup } }) => formatBinary(Number(backup.sizeBytes)),
		},
		{
			id: "actions",
			enableHiding: false,
			meta: { pinEnd: true },
			cell: ({ row: { original: backup } }) => (
				<Button
					variant="outline"
					size="sm"
					aria-label={`Restore the backup from ${madeAt(backup, pref)}`}
					disabled={blocked !== undefined}
					title={blocked}
					onClick={() => {
						onRestore(backup);
					}}
				>
					Restore
				</Button>
			),
		},
	];
}

/** The volume's daily backups, newest first, each of which a new volume can be restored from. */
export function VolumeBackupsSection({
	resource,
	env,
	spec,
}: {
	resource: Resource;
	env: Environment;
	spec: VolumeSpec;
}) {
	const pref = useTimePreferences();
	const { activeOrgId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const [restoring, setRestoring] = useState<VolumeBackup | null>(null);
	const query = useVolumeBackups(resource.id, env.id);
	const canReadWorkspace = activeOrgId !== null && holds(activeOrgId, resource.workspaceId, Scope.READ);
	const regionsQuery = useQuery(
		listRegions,
		{ environmentId: env.id },
		{ enabled: canReadWorkspace, refetchInterval: BACKUPS_REFRESH_MS },
	);
	const backupsError = useHeldRead(query);
	const regionError = useHeldRead(regionsQuery);
	const error = backupsError ?? regionError;
	const response = query.data;
	const region: RegionInfo | undefined = regionsQuery.data?.regions.find((r) => r.region === spec.region);
	const report = response?.backups;
	const rows = report?.backups.toReversed() ?? [];
	const offline = region?.availability === RegionAvailability.OFFLINE;
	const note = response === undefined ? null : listNote(response, offline);
	const heardMs = maybeTsMs(response?.regionReportedAt);
	const mayMissBackups = response?.enabled === true;
	const failure = report?.failure;

	const blockedReason = () => {
		if (activeOrgId === null || !holds(activeOrgId, resource.workspaceId, Scope.WRITE, resource.id)) return NEEDS_WRITE;
		if (!holds(activeOrgId, resource.workspaceId, Scope.WRITE)) return "Requires Write on the workspace";
		const restoreOff = response?.enabled === false ? "This region can’t restore backups" : undefined;
		return volumeRegionNote(region) ?? restoreOff;
	};
	const table = useDataTable("volume-backups", {
		columns: columns(pref, blockedReason(), setRestoring),
		data: rows,
		getRowId: (backup) => backup.id,
	});

	return (
		<Section title="Backups">
			{error !== null && (
				<div className="px-5 pt-4 pb-1">
					<PartialError
						title={backupsError === null ? "Couldn’t load the region’s status" : "Couldn’t load backups"}
						error={error}
						onRetry={async () => {
							// refetch() runs a disabled query too.
							const regions = canReadWorkspace ? regionsQuery.refetch() : undefined;
							await Promise.all([query.refetch(), regions]);
						}}
					/>
				</div>
			)}
			{response === undefined && error === null && (
				<div className="px-5 py-4">
					<Skeleton role="status" aria-label="Loading backups" className="h-12 w-full" />
				</div>
			)}
			{failure !== undefined && (
				<div className="px-5 pt-4 pb-1">
					<Notice
						tone="warn"
						title="The last backup failed"
						detail={failure.reason === "" ? undefined : failure.reason}
					>
						{`It failed on ${formatDateTime(maybeTsMs(failure.failedAt) ?? 0, false, false, pref)}.`}
					</Notice>
				</div>
			)}
			{offline && heardMs !== undefined && (
				<p className="m-0 px-5 pt-4 text-[13.5px] text-fg2">
					{`The region is offline. Loco last heard from it on ${formatDateTime(heardMs, false, false, pref)}`}
					{mayMissBackups ? ", so newer backups may be missing here." : "."}
				</p>
			)}
			{note !== null && <p className="m-0 px-5 py-4 text-[13.5px] text-fg3">{note}</p>}
			{rows.length > 0 && <DataTable table={table} label="Backups" />}
			{restoring !== null && (
				<RestoreBackupDialog
					source={resource}
					env={env}
					spec={spec}
					region={region}
					backupId={restoring.id}
					madeAt={madeAt(restoring, pref)}
					onClose={() => {
						setRestoring(null);
						// A refused restore can mean the list is out of date.
						void query.refetch();
					}}
				/>
			)}
		</Section>
	);
}
