import { EllipsisIcon, HardDriveIcon, Settings2Icon, Trash2Icon } from "lucide-react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { ResourceStatus, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { EmptyState } from "@/components/design/EmptyState";
import { FactsStrip } from "@/components/design/FactsStrip";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page } from "@/components/design/Page";
import { ResourceStatusBadge, StatusBadge } from "@/components/design/StatusBadge";
import { ToggleChip } from "@/components/design/ToggleChip";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { environmentStatus, failureNotice } from "@/lib/resource-status";
import { resourcePath, resourcesPath, withEnv } from "@/lib/routes";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { configuredVolume, sizeLabel, volumeState } from "@/lib/volume";
import { dayLabel } from "@/pages/bucket/bucket-page";
import { BEING_DELETED } from "@/pages/resources/row-status";
import { SettingsBackBar } from "@/pages/resource/SettingsBackBar";
import { StorageHeader } from "@/pages/resource/StorageHeader";

import { DeleteVolumeDialog } from "./DeleteVolumeDialog";
import { useVolumeDeletion } from "./useVolumeDeletion";
import { VolumeSettingsView } from "./VolumeSettings";
import { VolumeUsageSection } from "./VolumeUsage";

const CLOCK_TICK_MS = 60_000;

/** The page of a volume: its size, what uses it and how full it is, in one environment. */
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
	const [{ env, tab }, setParams] = useQueryStates({
		env: parseAsString,
		tab: parseAsStringLiteral(["overview", "settings"] as const).withDefault("overview"),
	});
	const [confirming, setConfirming] = useState(false);
	const [settingsOpened, setSettingsOpened] = useState(tab === "settings");
	if (tab === "settings" && !settingsOpened) setSettingsOpened(true);
	const envId = environmentId ?? "";
	const { environments } = useEnvironments();
	const environment = environments.find((e) => e.id === environmentId);
	const envName = environment?.name;
	const deletion = useVolumeDeletion(resource, environment, refresh);

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const canWrite = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.WRITE, resource.id);
	const canDelete = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.ADMIN, resource.id);
	const spec = configuredVolume(resource, envId);
	const state = volumeState(resource, envId);
	const user = state?.usedBy;
	const deleteAfterMs = maybeTsMs(state?.deleteAfter);
	const deleting = deleteAfterMs !== undefined;
	const status = environmentStatus(resource, environmentId);
	const notice = failureNotice(status);
	// The volume as the chosen environment has it.
	const shown = environmentId !== undefined && spec !== undefined ? { environmentId, spec } : undefined;
	const showSettings = shown !== undefined && settingsOpened;
	const showOverview = shown !== undefined && tab !== "settings";

	const handleDelete = async () => {
		const gone = deletion.deletion === "now";
		if (!(await deletion.confirmDelete())) return;
		setConfirming(false);
		// A volume deleted for good has no page left to show.
		if (gone && hasWs) void navigate(withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env));
	};

	const userLink = () => {
		if (user === undefined) return "Not attached";
		if (!hasWs) return user.resourceName;
		return (
			<Link
				to={resourcePath(activeOrgId, activeWorkspaceId, user.resourceId, env === null ? {} : { env })}
				className="underline underline-offset-2"
			>
				{user.resourceName}
			</Link>
		);
	};

	return (
		<Page className="gap-5">
			<StorageHeader
				resource={resource}
				environmentId={envId}
				type={{ label: "Volume", icon: <HardDriveIcon /> }}
				status={
					spec !== undefined &&
					(deleting ? (
						<StatusBadge {...BEING_DELETED} />
					) : (
						status?.status !== ResourceStatus.HEALTHY && <ResourceStatusBadge status={status?.status} />
					))
				}
				actions={
					<>
						<ToggleChip
							variant="button"
							className="h-7.5 px-2.5 text-[12.5px]"
							pressed={tab === "settings"}
							onPressedChange={(pressed) => {
								void setParams({ tab: pressed ? "settings" : null }, { history: "push" });
							}}
						>
							<Settings2Icon />
							Resource settings
						</ToggleChip>
						<DropdownMenu>
							<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
								<EllipsisIcon />
							</DropdownMenuTrigger>
							<DropdownMenuContent align="end" className="w-auto min-w-[200px] rounded-lg p-1">
								<DropdownMenuItem
									variant="destructive"
									disabled={!canDelete || spec === undefined || user !== undefined}
									title={canDelete ? undefined : NEEDS_ADMIN}
									onClick={() => {
										setConfirming(true);
									}}
								>
									<Trash2Icon />
									{deleting ? "Delete now" : "Delete volume"}
								</DropdownMenuItem>
							</DropdownMenuContent>
						</DropdownMenu>
					</>
				}
			/>

			{tab === "settings" && (
				<SettingsBackBar
					name={resource.name}
					envName={envName}
					onBack={() => {
						void setParams({ tab: null }, { history: "push" });
					}}
				/>
			)}
			{environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to see this volume.</EmptyState>
			)}
			{environmentId !== undefined && spec === undefined && (
				<EmptyState title="Not in this environment">
					{`${envName ?? "This environment"} has no copy of this volume. Switch environment to see it.`}
				</EmptyState>
			)}
			{shown !== undefined && deleting && (
				<Notice
					tone="warn"
					title="This volume is being deleted"
					action={
						<>
							<Button
								size="sm"
								disabled={!canWrite || deletion.restorePending}
								title={canWrite ? undefined : NEEDS_WRITE}
								onClick={() => void deletion.confirmRestore()}
							>
								Restore
							</Button>
							<Button
								variant="destructive-outline"
								size="sm"
								disabled={!canDelete}
								title={canDelete ? undefined : NEEDS_ADMIN}
								onClick={() => {
									setConfirming(true);
								}}
							>
								Delete now
							</Button>
						</>
					}
				>
					{`Loco removes its files on ${formatDateTime(deleteAfterMs, false, false, pref)}. Restore it to keep them.`}
				</Notice>
			)}
			{showSettings && (
				<div hidden={tab !== "settings"}>
					<VolumeSettingsView
						resource={resource}
						environmentId={shown.environmentId}
						deletion={deletion.deletion}
						canWrite={canWrite}
						canDelete={canDelete}
						onDelete={() => {
							setConfirming(true);
						}}
						onSaved={refresh}
					/>
				</div>
			)}
			{showOverview && (
				<>
					{notice !== null && (
						<Notice tone="bad" detail={notice.detail === "" ? undefined : notice.detail}>
							{notice.message}
						</Notice>
					)}
					<FactsStrip
						facts={[
							{ label: "Size", value: sizeLabel(shown.spec.sizeGib) },
							{
								label: "Region",
								value: <span className="font-mono">{shown.spec.region}</span>,
							},
							{ label: "Used by", value: userLink() },
							{
								label: "Created",
								value: dayLabel(maybeTsMs(resource.createdAt), nowMs, pref),
							},
						]}
					/>
					{user !== undefined && (
						<p className="m-0 text-[13px] text-fg3">
							To delete <InlineCode>{resource.name}</InlineCode>, detach it in the settings of{" "}
							<InlineCode>{user.resourceName}</InlineCode> first.
						</p>
					)}
					<VolumeUsageSection resourceId={resource.id} environmentId={shown.environmentId} />
				</>
			)}
			{environment !== undefined && (
				<DeleteVolumeDialog
					open={confirming}
					onOpenChange={setConfirming}
					resource={resource}
					environmentName={environment.name}
					deletion={deletion.deletion}
					pending={deletion.deletePending}
					onConfirm={() => void handleDelete()}
				/>
			)}
		</Page>
	);
}
