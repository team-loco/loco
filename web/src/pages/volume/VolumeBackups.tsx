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
import { CopyId } from "@/components/design/CopyId";
import { PartialError } from "@/components/design/ErrorState";
import { Notice } from "@/components/design/Notice";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { BACKUPS_REFRESH_MS, useVolumeBackups } from "@/hooks/useVolumeBackups";
import { formatBinary } from "@/lib/bucket";
import { formatDateTime, maybeTsMs, type TimePreferences } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";
import { reportsNoBackups, volumeRegionNote } from "@/lib/volume";

import { RestoreBackupDialog } from "./RestoreBackupDialog";
import { coreLevels } from "./volume-core";
import { CORE_HEIGHT, VolumeCore } from "./VolumeCore";
import type { Reading } from "./useVolumeReadings";

const ID_CHARS = 8;
const HEAD_PX = 28;
const ROW_PX = 32;

function madeAt(backup: VolumeBackup, pref: TimePreferences): string {
	return formatDateTime(maybeTsMs(backup.createdAt) ?? 0, true, false, pref);
}

/** What the list can't show on its own: why it is empty, or that it won't grow. */
function listNote(response: ListVolumeBackupsResponse, offline: boolean): string | null {
	const { enabled, backups: report } = response;
	const noneMade = "This region makes no backups.";
	if (report === undefined) {
		return reportsNoBackups(response) ? noneMade : "The region hasn't reported this volume's backups yet.";
	}
	const empty = report.backups.length === 0;
	if (!enabled) return empty ? noneMade : "This region makes no new backups.";
	if (offline) return null;
	if (report.runningSince !== undefined) return "A backup is being made.";
	return empty && report.failure === undefined
		? "No backups yet. Loco makes the first one within a day after the volume gets its first files."
		: null;
}

function Fact({ label, children }: { label: string; children: React.ReactNode }) {
	return (
		<div className="flex flex-col gap-1">
			<dt className="text-[12px] text-fg3">{label}</dt>
			<dd className="m-0 text-[20px] leading-tight tracking-[-0.01em]">{children}</dd>
		</div>
	);
}

/** The picked backup in the volume's core, beside the list it is picked from, and the fork of it. */
function BackupSample({
	backups,
	size,
	readings,
	used,
	blocked,
	daily,
	onFork,
}: {
	/** Newest first. */
	backups: readonly VolumeBackup[];
	size: number;
	readings: readonly Reading[] | undefined;
	/** The space used when last measured. */
	used: number | undefined;
	blocked: string | undefined;
	/** Whether the region still makes a backup each day. */
	daily: boolean;
	onFork: (backup: VolumeBackup) => void;
}) {
	const pref = useTimePreferences();
	const [pickedId, setPickedId] = useState<string | null>(null);
	const found = backups.findIndex((backup) => backup.id === pickedId);
	const row = Math.max(0, found);
	const picked = backups[row]!;
	const oldestFirst = backups.toReversed();
	const held = oldestFirst.map((backup) => Number(backup.sizeBytes));
	// With no readings, the backups are what is known of the volume's writes.
	const layers = coreLevels(readings === undefined || readings.length === 0 ? held : readings.map((r) => r.used));
	const listTop = (CORE_HEIGHT - HEAD_PX - backups.length * ROW_PX) / 2;
	const since = used === undefined ? undefined : used - Number(picked.sizeBytes);

	return (
		<div className="@container flex flex-col gap-5 px-5 py-5">
			<div className="flex flex-wrap items-start gap-x-0 gap-y-4">
				<VolumeCore
					size={size}
					layers={layers}
					levels={held}
					picked={backups.length - 1 - row}
					lineTo={listTop + HEAD_PX + row * ROW_PX + ROW_PX / 2}
					valueText={madeAt(picked, pref)}
					onPick={(index) => {
						setPickedId(oldestFirst[index]!.id);
					}}
				/>
				<div
					className="max-h-[350px] w-full max-w-[420px] min-w-[260px] overflow-y-auto @max-[672px]:!mt-0"
					style={{ marginTop: listTop }}
				>
					<div
						aria-hidden
						className="grid grid-cols-[minmax(0,1fr)_84px_72px] items-center gap-2.5 px-3 text-[12px] text-fg3"
						style={{ height: HEAD_PX }}
					>
						<span>Taken</span>
						<span>Backup ID</span>
						<span className="text-right">Held</span>
					</div>
					<ul aria-label="Backups" className="m-0 list-none p-0">
						{backups.map((backup, i) => (
							<li key={backup.id} className="flex items-center" style={{ height: ROW_PX }}>
								<button
									type="button"
									aria-current={i === row}
									onClick={() => {
										setPickedId(backup.id);
									}}
									className={cn(
										"grid h-7 w-full grid-cols-[minmax(0,1fr)_84px_72px] items-center gap-2.5 rounded-lg px-3 text-left text-[13px] whitespace-nowrap",
										i === row
											? "bg-brand/14 font-medium shadow-[inset_0_0_0_1.2px_var(--brand)]"
											: "hover:bg-foreground/6",
									)}
								>
									<span className="truncate">{madeAt(backup, pref)}</span>
									<span className="font-mono text-[12px] text-fg3">{backup.id.slice(0, ID_CHARS)}</span>
									<span className="text-right font-mono text-[12px] text-fg3">
										{formatBinary(Number(backup.sizeBytes))}
									</span>
								</button>
							</li>
						))}
					</ul>
				</div>
			</div>
			<dl className="m-0 flex flex-wrap gap-x-11 gap-y-4">
				<Fact label="Taken">{madeAt(picked, pref)}</Fact>
				<Fact label="Backup ID">
					<CopyId value={picked.id} title="Copy the backup ID" className="-mx-1.5 font-mono text-[20px]">
						{picked.id.slice(0, ID_CHARS)}
					</CopyId>
				</Fact>
				<Fact label="Held then">{formatBinary(Number(picked.sizeBytes))}</Fact>
				{since !== undefined && since >= 0 && <Fact label="Written since">{formatBinary(since)}</Fact>}
			</dl>
			<div className="flex flex-col items-start gap-2">
				<Button
					disabled={blocked !== undefined}
					title={blocked}
					onClick={() => {
						onFork(picked);
					}}
				>
					Fork a volume from this backup
				</Button>
				<p className="m-0 text-[13px] text-fg3">
					{daily ? "Taken daily. " : ""}Forking creates a new volume and leaves this one as it is.
				</p>
			</div>
		</div>
	);
}

/** The volume's daily backups, newest first, each of which a new volume can be forked from. */
export function VolumeBackupsSection({
	resource,
	env,
	spec,
	readings,
	used,
}: {
	resource: Resource;
	env: Environment;
	spec: VolumeSpec;
	readings: readonly Reading[] | undefined;
	used: number | undefined;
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
			{rows.length > 0 && (
				<BackupSample
					backups={rows}
					size={spec.sizeGib * 1024 ** 3}
					readings={readings}
					used={used}
					blocked={blockedReason()}
					daily={response?.enabled === true}
					onFork={setRestoring}
				/>
			)}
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
