import { createQueryOptions, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueries, useQueryClient } from "@tanstack/react-query";
import { createDeployment, getDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { DeploymentTrigger, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceStatus, ResourceType, type EnvironmentStatus, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import {
	ActivityIcon,
	ChevronsUpDownIcon,
	CopyIcon,
	FolderOpenIcon,
	PencilIcon,
	RocketIcon,
	RotateCwIcon,
	ScrollTextIcon,
	Settings2Icon,
	Trash2Icon,
	Undo2Icon,
} from "lucide-react";
import { useState } from "react";
import { useLocation, useNavigate } from "react-router";

import { ResourceRowMenu } from "@/components/ResourceRowMenu";
import { Dialog } from "@/components/design/Dialog";
import { DropdownMenuItem, DropdownMenuSeparator } from "@/components/design/DropdownMenu";
import { withCode } from "@/components/design/InlineCode";
import { RowMenu } from "@/components/design/RowMenu";
import { useCopy } from "@/hooks/useCopy";
import { useDrafts } from "@/hooks/useDrafts";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { deploymentRegions } from "@/lib/deployment-utils";
import { getErrorMessage, toastConnectError } from "@/lib/error-handler";
import { pluralize } from "@/lib/format";
import { bucketAddress } from "@/lib/bucket";
import { BucketCopyItems } from "@/pages/bucket/BucketCopyItems";
import { environmentStatus } from "@/lib/resource-status";
import { volumeState } from "@/lib/volume";
import { activitySearch, draftSearch, observabilityPath, resourcePath } from "@/lib/routes";
import { toast } from "@/lib/toast";
import { RedeployDialogContent, RollbackDialogContent } from "@/pages/resource/Dialogs";
import { buildRegions, depTag, focusRegion } from "@/pages/resource/model";
import {
	createDeployments,
	currentSources,
	toastRedeploying,
	withKeys,
	type KeyedSource,
} from "@/pages/resource/redeploy";
import { DiscardDraftDialog } from "@/pages/resources/DiscardDraftDialog";
import { DeleteVolumeDialog } from "@/pages/volume/DeleteVolumeDialog";
import { useVolumeDeletion } from "@/pages/volume/useVolumeDeletion";

import { useCells } from "./cells";
import { isDraftRow, linkEnvironment, type DraftRow, type ListRow, type ResourceRow } from "./table";

interface Rollback {
	target: Deployment;
	current: Deployment | undefined;
	/** Sent by every confirm of this rollback, so a retry after a lost reply rolls back once. */
	idempotencyKey: string;
}

/** The roll back item of the focus region, shown once the regions' rollback targets load; the menu mounts it only while open. */
function RollbackItem({
	resource,
	environmentId,
	environment,
	deployments,
	canWrite,
	onRollBack,
}: {
	resource: Resource;
	environmentId: string;
	environment: EnvironmentStatus | undefined;
	deployments: Deployment[];
	canWrite: boolean;
	onRollBack: (rollback: Rollback) => void;
}) {
	const transport = useTransport();
	const ids = [...new Set((environment?.regions ?? []).map((r) => r.lastGoodDeploymentId).filter((id) => id !== ""))];
	const lastGood = useQueries({
		queries: ids.map((deploymentId) => createQueryOptions(getDeployment, { deploymentId }, { transport })),
	}).flatMap((q) => (q.data?.deployment === undefined ? [] : [q.data.deployment]));
	const focus = focusRegion(buildRegions(resource, [], environmentId, environment, [...deployments, ...lastGood]));
	const target = focus?.lastGood;
	if (target === undefined) return null;
	return (
		<DropdownMenuItem
			disabled={!canWrite}
			title={canWrite ? undefined : NEEDS_WRITE}
			onClick={() => {
				onRollBack({ target, current: focus?.current, idempotencyKey: crypto.randomUUID() });
			}}
		>
			<Undo2Icon className="text-fg3" />
			<span className="flex-1">Roll back</span>
			<span className="font-mono text-[11.5px] text-fg3">to {depTag(target)}</span>
		</DropdownMenuItem>
	);
}

function restartNote(onScreen: boolean, rollingOut: boolean, replicas: number): string {
	if (!onScreen) return "not deployed here";
	return rollingOut ? "rollout in progress" : pluralize(replicas, "replica");
}

function ResourceActions({ row }: { row: ResourceRow }) {
	const { orgId, workspaceId, environments, active } = useCells();
	const navigate = useNavigate();
	const { search } = useLocation();
	const [, copy] = useCopy();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const deploy = useMutation(createDeployment);
	const [rollback, setRollback] = useState<Rollback | null>(null);
	const [restarting, setRestarting] = useState<KeyedSource[] | null>(null);
	const { resource, address } = row;
	const canWrite = useMyScopes().holds(orgId, workspaceId, Scope.WRITE, resource.id);
	const env = linkEnvironment(row, environments, active);
	const envId = env?.id ?? "";
	const envSlug = env?.slug ?? null;
	const cell = env === undefined ? undefined : row.cells.get(env.id);
	const environment = environmentStatus(resource, envId);
	const rollingOut = cell?.status === ResourceStatus.DEPLOYING;
	// Restart and roll back act on the environment on screen; a row deployed only elsewhere offers neither.
	const onScreen = env !== undefined && env.id === active?.id;
	const restartReady = onScreen && cell?.deployment !== undefined && !rollingOut;
	const mayAct = canWrite && !deploy.isPending;
	const restartable = mayAct && restartReady;
	const tab = (name: "settings" | "scaling") =>
		resourcePath(orgId, workspaceId, resource.id, { tab: name, env: envSlug });

	const refresh = async () => {
		await invalidateDeploys(queryClient, transport, workspaceId, resource.id);
	};

	const rollBack = async ({ target: to, idempotencyKey }: Rollback) => {
		try {
			await deploy.mutateAsync({
				resourceId: resource.id,
				regions: deploymentRegions(to),
				environmentId: to.environmentId,
				trigger: DeploymentTrigger.ROLLBACK,
				sourceDeploymentId: to.id,
				idempotencyKey,
			});
			setRollback(null);
			toast.success(withCode`Rolling back ${resource.name} to ${depTag(to)}`);
			await refresh();
			return null;
		} catch (err) {
			toastConnectError(err, withCode`Failed to roll back ${resource.name}`);
			return getErrorMessage(err, "Failed to create deployment");
		}
	};

	const restart = async (sources: KeyedSource[]) => {
		const failures = await createDeployments(deploy.mutateAsync, resource.id, sources, DeploymentTrigger.REDEPLOY);
		if (failures.length === 0) setRestarting(null);
		await refresh();
		if (failures.length > 0)
			toastConnectError(new Error(failures.join("\n")), withCode`Failed to restart ${resource.name}`);
		else toastRedeploying(resource.name, sources);
		return failures.length > 0 ? failures.join("\n") : null;
	};

	return (
		<>
			<ResourceRowMenu resource={resource} workspaceId={workspaceId}>
				{row.cells.size === 0 ? (
					<DropdownMenuItem onClick={() => void navigate(resourcePath(orgId, workspaceId, resource.id))}>
						<RocketIcon className="text-fg3" />
						Deploy
					</DropdownMenuItem>
				) : (
					<DropdownMenuItem
						onClick={() =>
							void navigate(observabilityPath(orgId, workspaceId, "logs", { env: envSlug, r: [resource.slug] }))
						}
					>
						<ScrollTextIcon className="text-fg3" />
						View logs
					</DropdownMenuItem>
				)}
				<DropdownMenuItem onClick={() => void navigate({ search: activitySearch(search, resource.slug) })}>
					<ActivityIcon className="text-fg3" />
					View events
				</DropdownMenuItem>
				<DropdownMenuSeparator />
				<DropdownMenuItem
					disabled={!restartable}
					title={canWrite ? undefined : NEEDS_WRITE}
					onClick={() => {
						setRestarting(withKeys(currentSources(buildRegions(resource, [], envId, environment, row.deployments))));
					}}
				>
					<RotateCwIcon className="text-fg3" />
					<span className="flex-1">Restart</span>
					<span className="font-mono text-[11.5px] text-fg3">
						{restartNote(onScreen, rollingOut, cell?.desired ?? 0)}
					</span>
				</DropdownMenuItem>
				<DropdownMenuItem onClick={() => void navigate(tab("scaling"))}>
					<ChevronsUpDownIcon className="text-fg3" />
					Scale
				</DropdownMenuItem>
				{onScreen && (
					<RollbackItem
						resource={resource}
						environmentId={envId}
						environment={environment}
						deployments={row.deployments}
						canWrite={canWrite}
						onRollBack={setRollback}
					/>
				)}
				<DropdownMenuSeparator />
				<DropdownMenuItem onClick={() => void navigate(tab("settings"))}>
					<Settings2Icon className="text-fg3" />
					Settings
				</DropdownMenuItem>
				{address !== null && (
					<DropdownMenuItem
						onClick={() => {
							copy("address", `https://${address}`, `Copied https://${address}`);
						}}
					>
						<CopyIcon className="text-fg3" />
						Copy address
					</DropdownMenuItem>
				)}
				<DropdownMenuSeparator />
			</ResourceRowMenu>
			<Dialog
				open={restarting !== null}
				onOpenChange={(open: boolean) => {
					if (!open) setRestarting(null);
				}}
			>
				{restarting !== null && (
					<RedeployDialogContent
						resourceName={resource.name}
						running={restarting.map((s) => s.deployment)}
						pending={deploy.isPending}
						onConfirm={async () => await restart(restarting)}
					/>
				)}
			</Dialog>
			<Dialog
				open={rollback !== null}
				onOpenChange={(open: boolean) => {
					if (!open) setRollback(null);
				}}
			>
				{rollback !== null && (
					<RollbackDialogContent
						resourceName={resource.name}
						target={rollback.target}
						current={rollback.current}
						regions={deploymentRegions(rollback.target)}
						pending={deploy.isPending}
						onConfirm={async () => await rollBack(rollback)}
					/>
				)}
			</Dialog>
		</>
	);
}

function BucketActions({ row }: { row: ResourceRow }) {
	const { orgId, workspaceId, environments, active } = useCells();
	const navigate = useNavigate();
	const { resource } = row;
	const env = linkEnvironment(row, environments, active);
	const envSlug = env?.slug ?? null;
	const objects = resourcePath(orgId, workspaceId, resource.id, { env: envSlug, browse: "1" });
	const settings = resourcePath(orgId, workspaceId, resource.id, { tab: "settings", env: envSlug });
	return (
		<ResourceRowMenu resource={resource} workspaceId={workspaceId}>
			<DropdownMenuItem onClick={() => void navigate(objects)}>
				<FolderOpenIcon className="text-fg3" />
				Browse objects
			</DropdownMenuItem>
			<BucketCopyItems address={bucketAddress(resource, env?.id)} />
			<DropdownMenuSeparator />
			<DropdownMenuItem onClick={() => void navigate(settings)}>
				<Settings2Icon className="text-fg3" />
				Settings
			</DropdownMenuItem>
			<DropdownMenuSeparator />
		</ResourceRowMenu>
	);
}

function VolumeActions({ row }: { row: ResourceRow }) {
	const { orgId, workspaceId, environments, active } = useCells();
	const navigate = useNavigate();
	const { holds } = useMyScopes();
	const [confirming, setConfirming] = useState(false);
	const { resource } = row;
	const env = linkEnvironment(row, environments, active);
	const deletion = useVolumeDeletion(resource, env);
	const canWrite = holds(orgId, workspaceId, Scope.WRITE, resource.id);
	const canDelete = holds(orgId, workspaceId, Scope.ADMIN, resource.id);
	const state = volumeState(resource, env?.id ?? "");
	const user = state?.usedBy;
	const deleting = state?.deleteAfter !== undefined;
	const deletable = env !== undefined && user === undefined;
	const settings = resourcePath(orgId, workspaceId, resource.id, { tab: "settings", env: env?.slug ?? null });

	const confirmDelete = async () => {
		if (await deletion.confirmDelete()) setConfirming(false);
	};

	return (
		<>
			<RowMenu label={`Actions for ${resource.name}`}>
				<DropdownMenuItem onClick={() => void navigate(settings)}>
					<Settings2Icon className="text-fg3" />
					Settings
				</DropdownMenuItem>
				<DropdownMenuSeparator />
				{deleting && (
					<DropdownMenuItem
						disabled={!canWrite || deletion.restorePending}
						title={canWrite ? undefined : NEEDS_WRITE}
						onClick={() => void deletion.confirmRestore()}
					>
						<Undo2Icon className="text-fg3" />
						Restore
					</DropdownMenuItem>
				)}
				<DropdownMenuItem
					variant="destructive"
					disabled={!canDelete || !deletable}
					title={canDelete ? undefined : NEEDS_ADMIN}
					onClick={() => {
						setConfirming(true);
					}}
				>
					<Trash2Icon />
					<span className="flex-1">{deleting ? "Delete now" : "Delete volume"}</span>
					{user !== undefined && (
						<span className="text-[11.5px] text-fg3">
							{user.detached ? `Still running on ${user.resourceName}` : `Used by ${user.resourceName}`}
						</span>
					)}
				</DropdownMenuItem>
			</RowMenu>
			{env !== undefined && (
				<DeleteVolumeDialog
					open={confirming}
					onOpenChange={setConfirming}
					resource={resource}
					environmentId={env.id}
					environmentName={env.name}
					deletion={deletion.deletion}
					pending={deletion.deletePending}
					onConfirm={() => void confirmDelete()}
				/>
			)}
		</>
	);
}

function DraftActions({ row }: { row: DraftRow }) {
	const { orgId, workspaceId } = useCells();
	const navigate = useNavigate();
	const { search } = useLocation();
	const { discard } = useDrafts(orgId, workspaceId, row.environmentId);
	const [discarding, setDiscarding] = useState(false);
	const { draft } = row;
	return (
		<>
			<RowMenu label={`Actions for ${draft.name}`} title={draft.name} monoTitle>
				<DropdownMenuItem onClick={() => void navigate(draftSearch(search, draft.id))}>
					<PencilIcon className="text-fg3" />
					Edit draft
				</DropdownMenuItem>
				<DropdownMenuSeparator />
				<DropdownMenuItem
					variant="destructive"
					onClick={() => {
						setDiscarding(true);
					}}
				>
					<Trash2Icon />
					Discard draft
				</DropdownMenuItem>
			</RowMenu>
			<DiscardDraftDialog
				name={draft.name}
				open={discarding}
				onDiscard={() => {
					discard(draft.id);
				}}
				onClose={() => {
					setDiscarding(false);
				}}
			/>
		</>
	);
}

/** The one row menu of a resource list: a resource's actions, or a draft's. */
export function RowActions({ row }: { row: ListRow }) {
	if (isDraftRow(row)) return <DraftActions row={row} />;
	if (row.resource.type === ResourceType.VOLUME) return <VolumeActions row={row} />;
	return row.resource.type === ResourceType.BUCKET ? <BucketActions row={row} /> : <ResourceActions row={row} />;
}
