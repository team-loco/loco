import { ArrowLeftIcon, EllipsisIcon } from "lucide-react";
import { parseAsString, useQueryState } from "nuqs";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { ResourceStatus, type Resource, type VolumeUser } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { EmptyState } from "@/components/design/EmptyState";
import { Notice } from "@/components/design/Notice";
import { Page } from "@/components/design/Page";
import { ResourceStatusBadge, StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";
import { VOLUME_NEARLY_FULL } from "@/components/design/VolumeTank";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { useVolumeBackups } from "@/hooks/useVolumeBackups";
import { useWidth } from "@/hooks/useWidth";
import { environmentStatus, failureNotice } from "@/lib/resource-status";
import { resourcePath, resourcesPath, withEnv } from "@/lib/routes";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { configuredVolume, mayHaveBackups, volumeState } from "@/lib/volume";
import { Switcher } from "@/pages/resource/ResourceHeader";

import { AttachResourceDialog } from "./AttachResourceDialog";
import { DeleteVolumeDialog } from "./DeleteVolumeDialog";
import { GrowVolumeDialog } from "./GrowVolumeDialog";
import { RenameVolumeDialog } from "./RenameVolumeDialog";
import { useVolumeDeletion } from "./useVolumeDeletion";
import { useVolumeReadings } from "./useVolumeReadings";
import { VolumeBackupsSection } from "./VolumeBackups";
import { VolumeDanger } from "./VolumeDanger";
import { VolumeHero } from "./VolumeHero";
import { VolumeUsageChart } from "./VolumeUsageChart";

const CLOCK_TICK_MS = 60_000;

/** The statuses that say something is wrong with the volume. */
const TROUBLED = new Set([ResourceStatus.DEGRADED, ResourceStatus.UNAVAILABLE, ResourceStatus.UNKNOWN]);

function stateStyle(deleting: boolean, restoring: boolean, user: VolumeUser | undefined): StatusStyle {
	if (deleting) return { label: "Deleting", glyph: "err" };
	if (restoring) return { label: "Restoring", glyph: "spin" };
	if (user === undefined) return { label: "Not attached", glyph: "off" };
	if (user.detached) return { label: "Detached, still running", glyph: "warn" };
	return { label: "Attached", glyph: "ok" };
}

type Open = "grow" | "attach" | "rename" | "delete" | null;

/** The page of a volume: how full it is, what uses it and its backups, in one environment. */
export function VolumePage({
	resource,
	environmentId,
	refresh,
}: {
	resource: Resource;
	environmentId: string | undefined;
	refresh: () => Promise<void>;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const navigate = useNavigate();
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const pref = useTimePreferences();
	const { holds } = useMyScopes();
	const [env] = useQueryState("env", parseAsString);
	const [open, setOpen] = useState<Open>(null);
	const [titleWidth, measureTitle] = useWidth();
	const envId = environmentId ?? "";
	const { environments } = useEnvironments();
	const environment = environments.find((e) => e.id === environmentId);
	const deletion = useVolumeDeletion(resource, environment, refresh);

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const canWrite = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.WRITE, resource.id);
	const canDelete = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.ADMIN, resource.id);
	const spec = configuredVolume(resource, envId);
	const state = volumeState(resource, envId);
	const user = state?.usedBy;
	const deleteAfterMs = maybeTsMs(state?.deleteAfter);
	const deleting = deleteAfterMs !== undefined;
	const restoring = state?.restoring === true && !deleting;
	const status = environmentStatus(resource, environmentId);
	const backups = useVolumeBackups(resource.id, envId, deleting);
	const history = useVolumeReadings(resource.workspaceId, envId, resource.id);
	const notice = failureNotice(status);
	const writeReason = canWrite ? undefined : NEEDS_WRITE;
	const { usage } = history;
	const used = usage == null ? undefined : Number(usage.usedBytes);
	const full = usage == null ? Infinity : Number(usage.capacityBytes) * VOLUME_NEARLY_FULL;
	const nearlyFull = !deleting && used !== undefined && used >= full;
	const shown = environment !== undefined && spec !== undefined ? { environment, spec } : undefined;

	const handleDelete = async () => {
		const gone = deletion.deletion === "now";
		if (!(await deletion.confirmDelete())) return;
		setOpen(null);
		// A volume deleted for good has no page left to show.
		if (gone && hasWs) void navigate(withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env));
	};
	const close = () => {
		setOpen(null);
	};
	const grow = () => {
		setOpen("grow");
	};
	const askDelete = () => {
		setOpen("delete");
	};

	return (
		<Page className="gap-5">
			<div className="flex flex-wrap items-start justify-between gap-4">
				<div className="flex min-w-0 grow basis-64 flex-col gap-2">
					{user !== undefined && hasWs && (
						<Link
							to={resourcePath(activeOrgId, activeWorkspaceId, user.resourceId, env === null ? {} : { env })}
							aria-label={`Back to ${user.resourceName}`}
							className="flex w-fit items-center gap-1.5 text-[13px] text-fg2 hover:text-foreground"
						>
							<ArrowLeftIcon className="size-3.5" />
							{user.resourceName}
						</Link>
					)}
					<div className="flex flex-wrap items-center gap-3">
						<div className="flex items-center gap-1">
							<h1
								ref={measureTitle}
								className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all"
							>
								{resource.name}
							</h1>
							<Switcher current={resource} environmentId={envId} offset={titleWidth + 4} />
						</div>
						{shown !== undefined && <StatusBadge {...stateStyle(deleting, restoring, user)} />}
						{shown !== undefined && status !== undefined && TROUBLED.has(status.status) && (
							<ResourceStatusBadge status={status.status} />
						)}
					</div>
					{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
				</div>
				{shown !== undefined && (
					<div className="flex shrink-0 flex-wrap items-center gap-2">
						<Button variant="outline" size="sm" disabled={!canWrite || deleting} title={writeReason} onClick={grow}>
							Grow
						</Button>
						{user === undefined && (
							<Button
								size="sm"
								disabled={deleting}
								onClick={() => {
									setOpen("attach");
								}}
							>
								Attach to a resource
							</Button>
						)}
						<DropdownMenu>
							<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
								<EllipsisIcon />
							</DropdownMenuTrigger>
							<DropdownMenuContent align="end" className="w-auto min-w-[220px]">
								<DropdownMenuItem
									disabled={!canWrite}
									title={writeReason}
									onClick={() => {
										setOpen("rename");
									}}
								>
									Edit name and description
								</DropdownMenuItem>
							</DropdownMenuContent>
						</DropdownMenu>
					</div>
				)}
			</div>

			{environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to see this volume.</EmptyState>
			)}
			{environmentId !== undefined && spec === undefined && (
				<EmptyState title="Not in this environment">
					{`${environment?.name ?? "This environment"} has no copy of this volume. Switch environment to see it.`}
				</EmptyState>
			)}
			{shown !== undefined && (
				<>
					{deleting && (
						<Notice
							tone="warn"
							title="This volume is being deleted"
							action={
								<>
									<Button
										size="sm"
										disabled={!canWrite || deletion.restorePending}
										title={writeReason}
										onClick={() => void deletion.confirmRestore()}
									>
										Restore
									</Button>
									<Button
										variant="destructive-outline"
										size="sm"
										disabled={!canDelete}
										title={canDelete ? undefined : NEEDS_ADMIN}
										onClick={askDelete}
									>
										Delete now
									</Button>
								</>
							}
						>
							{`Loco removes its files${mayHaveBackups(backups.data) ? " and backups" : ""} on ${formatDateTime(deleteAfterMs, false, false, pref)}. Restore it to keep them.`}
						</Notice>
					)}
					{restoring && notice === null && (
						<Notice title="Restoring files">
							Loco is restoring the backup's files to this volume. A service or job you attach starts once they are
							there.
						</Notice>
					)}
					{notice !== null && (
						<Notice tone="bad" detail={notice.detail === "" ? undefined : notice.detail}>
							{notice.message}
						</Notice>
					)}
					{nearlyFull && (
						<Notice
							tone="warn"
							action={
								<Button size="sm" variant="outline" disabled={!canWrite} title={writeReason} onClick={grow}>
									Grow volume
								</Button>
							}
						>
							This volume is nearly full. Writes fail when it fills up.
						</Notice>
					)}
					<VolumeHero
						resource={resource}
						environmentId={shown.environment.id}
						env={env}
						spec={shown.spec}
						user={user}
						deleteAfterMs={deleteAfterMs}
						history={history}
						nowMs={nowMs}
					/>
					<VolumeUsageChart history={history} sizeGib={shown.spec.sizeGib} nowMs={nowMs} />
					<VolumeBackupsSection
						resource={resource}
						env={shown.environment}
						spec={shown.spec}
						readings={history.readings}
						used={used}
					/>
					<VolumeDanger
						resource={resource}
						env={shown.environment}
						user={user}
						deletion={deletion.deletion}
						deleting={deleting}
						canDelete={canDelete}
						onDelete={askDelete}
						onDetached={refresh}
					/>
					{open === "grow" && (
						<GrowVolumeDialog
							resource={resource}
							environmentId={shown.environment.id}
							onSaved={refresh}
							onClose={close}
						/>
					)}
					{open === "attach" && (
						<AttachResourceDialog
							volume={resource}
							env={shown.environment}
							region={shown.spec.region}
							onDone={refresh}
							onClose={close}
						/>
					)}
					{open === "rename" && <RenameVolumeDialog resource={resource} onSaved={refresh} onClose={close} />}
				</>
			)}
			{environment !== undefined && (
				<DeleteVolumeDialog
					open={open === "delete"}
					onOpenChange={(next) => {
						if (!next) close();
					}}
					resource={resource}
					environmentId={environment.id}
					environmentName={environment.name}
					deletion={deletion.deletion}
					pending={deletion.deletePending}
					onConfirm={() => void handleDelete()}
				/>
			)}
		</Page>
	);
}
