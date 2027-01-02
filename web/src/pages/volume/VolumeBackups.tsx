import { useMutation, useQuery } from "@connectrpc/connect-query";
import { listRegions, triggerVolumeBackup } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	RegionAvailability,
	type ListVolumeBackupsResponse,
	type RegionInfo,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import type { VolumeBackup, VolumeSpec } from "@gen/loco/deployment/v1/volume_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { useRef, useState } from "react";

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
import { getErrorMessage } from "@/lib/error-handler";
import { formatDateTime, maybeTsMs, type TimePreferences } from "@/lib/time";
import { toast } from "@/lib/toast";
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
/** The rows the list shows before it scrolls. */
const MAX_ROWS = 9;
/** How close to the list's edge the line to a row that is scrolled away stops. */
const LINE_INSET_PX = 4;
const COLUMNS =
	"grid grid-cols-[minmax(0,1fr)_60px_44px_52px] items-center gap-1.5 px-2 @min-[420px]:grid-cols-[minmax(0,1fr)_84px_62px_72px] @min-[420px]:gap-2.5 @min-[420px]:px-3";

function madeAt(backup: VolumeBackup, pref: TimePreferences): string {
	return formatDateTime(maybeTsMs(backup.createdAt) ?? 0, true, false, pref);
}

/** What the list can't show on its own: why it is empty, or that it won't grow. */
function listNote(response: ListVolumeBackupsResponse, offline: boolean): string | null {
	const { enabled, backups: report } = response;
	const noneMade = "This region makes no backups.";
	if (report === undefined) {
		if (response.requestedAt !== undefined) return "A manual backup is waiting to start.";
		return reportsNoBackups(response) ? noneMade : "The region hasn't reported this volume's backups yet.";
	}
	const empty = report.backups.length === 0;
	if (response.requestedAt !== undefined) {
		return report.runningManual ? "A manual backup is being made." : "A manual backup is waiting to start.";
	}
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
	blocked,
	daily,
	onFork,
}: {
	/** Newest first. */
	backups: readonly VolumeBackup[];
	size: number;
	readings: readonly Reading[] | undefined;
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
	const [scrollTop, setScrollTop] = useState(0);
	const listRef = useRef<HTMLUListElement>(null);
	const oldestFirst = backups.toReversed();
	const held = oldestFirst.map((backup) => Number(backup.sizeBytes));
	// With no readings, the backups are what is known of the volume's writes.
	const layers = coreLevels(readings === undefined || readings.length === 0 ? held : readings.map((r) => r.used));
	const listHeight = Math.min(backups.length, MAX_ROWS) * ROW_PX;
	const listTop = (CORE_HEIGHT - HEAD_PX - listHeight) / 2;
	const rowMiddle = row * ROW_PX + ROW_PX / 2 - scrollTop;
	const lineAt = Math.max(LINE_INSET_PX, Math.min(listHeight - LINE_INSET_PX, rowMiddle));

	/** Picks a backup from the core, and scrolls its row into the list. */
	const pickInCore = (index: number) => {
		const id = oldestFirst[index]!.id;
		setPickedId(id);
		const list = listRef.current;
		if (list === null) return;
		const top = (backups.length - 1 - index) * ROW_PX;
		list.scrollTop = Math.max(top + ROW_PX - listHeight, Math.min(top, list.scrollTop));
	};

	return (
		<div className="@container flex flex-col gap-5 px-5 py-5">
			<div className="flex flex-wrap items-start gap-x-0 gap-y-4">
				<VolumeCore
					size={size}
					layers={layers}
					levels={held}
					picked={backups.length - 1 - row}
					lineTo={listTop + HEAD_PX + lineAt}
					lineOff={lineAt !== rowMiddle}
					valueText={madeAt(picked, pref)}
					onPick={pickInCore}
				/>
				<div className="w-full max-w-[440px] min-w-[260px] @max-[672px]:!mt-0" style={{ marginTop: listTop }}>
					<div aria-hidden className={cn(COLUMNS, "text-[12px] text-fg3")} style={{ height: HEAD_PX }}>
						<span>Taken</span>
						<span>Backup ID</span>
						<span>Kind</span>
						<span className="text-right">Held</span>
					</div>
					<ul
						ref={listRef}
						aria-label="Backups"
						className="m-0 list-none overflow-y-auto p-0 [scrollbar-width:thin]"
						style={{ maxHeight: listHeight }}
						onScroll={(e) => {
							setScrollTop(e.currentTarget.scrollTop);
						}}
					>
						{backups.map((backup, i) => (
							<li key={backup.id} className="flex items-center" style={{ height: ROW_PX }}>
								<button
									type="button"
									aria-current={i === row}
									onClick={() => {
										setPickedId(backup.id);
									}}
									className={cn(
										COLUMNS,
										"h-7 w-full rounded-lg text-left text-[13px] whitespace-nowrap",
										i === row
											? "bg-brand/14 font-medium shadow-[inset_0_0_0_1.2px_var(--brand)]"
											: "hover:bg-foreground/6",
									)}
								>
									<span className="truncate">{madeAt(backup, pref)}</span>
									<span className="font-mono text-[12px] text-fg3">{backup.id.slice(0, ID_CHARS)}</span>
									<span className="text-[12.5px] text-fg3">{backup.manual ? "Manual" : "Daily"}</span>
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
					{daily ? "Taken daily, and whenever you back up yourself. " : ""}Forking creates a new volume and leaves this
					one as it is.
				</p>
			</div>
		</div>
	);
}

/** The volume's backups, newest first, each of which a new volume can be forked from, and Back up now. */
export function VolumeBackupsSection({
	resource,
	env,
	spec,
	readings,
	deleting,
}: {
	resource: Resource;
	env: Environment;
	spec: VolumeSpec;
	readings: readonly Reading[] | undefined;
	deleting: boolean;
}) {
	const pref = useTimePreferences();
	const { activeOrgId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const [restoring, setRestoring] = useState<VolumeBackup | null>(null);
	const canReadWorkspace = activeOrgId !== null && holds(activeOrgId, resource.workspaceId, Scope.READ);
	const regionsQuery = useQuery(
		listRegions,
		{ environmentId: env.id },
		{ enabled: canReadWorkspace, refetchInterval: BACKUPS_REFRESH_MS },
	);
	const region: RegionInfo | undefined = regionsQuery.data?.regions.find((r) => r.region === spec.region);
	const offline = region?.availability === RegionAvailability.OFFLINE;
	const query = useVolumeBackups(resource.id, env.id, true, !offline);
	const backupsError = useHeldRead(query);
	const regionError = useHeldRead(regionsQuery);
	const error = backupsError ?? regionError;
	const response = query.data;
	const report = response?.backups;
	const rows = report?.backups.toReversed() ?? [];
	const note = response === undefined ? null : listNote(response, offline);
	const heardMs = maybeTsMs(response?.regionReportedAt);
	const mayMissBackups = response?.enabled === true;
	const failure = report?.failure;

	const trigger = useMutation(triggerVolumeBackup);
	const writesVolume = activeOrgId !== null && holds(activeOrgId, resource.workspaceId, Scope.WRITE, resource.id);
	const backupBlocked = () => {
		if (!writesVolume) return NEEDS_WRITE;
		if (deleting) return "The volume is being deleted";
		if (response?.enabled === false) return "This region makes no new backups";
		if (offline) return "The region is offline";
		if (response?.requestedAt !== undefined) return "A backup is already on its way";
		return undefined;
	};
	const backupReason = backupBlocked();
	/** The list is not read yet, or the request is on its way to the API. */
	const busy = response === undefined || trigger.isPending;
	const backUp = () => {
		trigger.mutate(
			{ resourceId: resource.id, environmentId: env.id },
			{
				onSuccess: () => {
					toast.success("Backup requested");
					void query.refetch();
				},
			},
		);
	};

	const blockedReason = () => {
		if (!writesVolume) return NEEDS_WRITE;
		if (!holds(activeOrgId, resource.workspaceId, Scope.WRITE)) return "Requires Write on the workspace";
		const restoreOff = response?.enabled === false ? "This region can’t restore backups" : undefined;
		return volumeRegionNote(region) ?? restoreOff;
	};

	return (
		<Section
			title="Backups"
			actions={
				<Button
					variant="outline"
					size="sm"
					disabled={busy || backupReason !== undefined}
					title={backupReason}
					onClick={backUp}
				>
					Back up now
				</Button>
			}
		>
			{trigger.error !== null && (
				<div className="px-5 pt-4 pb-1">
					<Notice tone="bad">{getErrorMessage(trigger.error, "Couldn't ask for a backup")}</Notice>
				</div>
			)}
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
