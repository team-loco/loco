import { useQuery } from "@connectrpc/connect-query";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource, type VolumeUser } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useState } from "react";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { PartialError } from "@/components/design/ErrorState";
import { Notice } from "@/components/design/Notice";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useVolumeRetention } from "@/hooks/useVolumeRetention";
import { toast } from "@/lib/toast";
import { volumeFreeSteps } from "@/lib/volume";

import type { VolumeDeletion } from "./DeleteVolumeDialog";
import { useAttachVolume } from "./useAttachVolume";

/** Takes the volume off the service or job that has it. */
function Detach({ user, env, onDone }: { user: VolumeUser; env: Environment; onDone: () => Promise<void> }) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const reads = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.READ, user.resourceId);
	const query = useQuery(getResource, { key: { case: "resourceId", value: user.resourceId } }, { enabled: reads });
	const error = useHeldRead(query);
	const resource = query.data?.resource;
	if (!reads) {
		const label = `Detach from ${user.resourceName}`;
		return (
			<DangerZone
				title={label}
				description="The volume and its data are kept."
				actionLabel={label}
				blockedReason={`You need Read on ${user.resourceName} to detach the volume.`}
				onAction={() => {}}
			/>
		);
	}
	if (resource !== undefined) return <DetachFrom resource={resource} env={env} onDone={onDone} />;
	if (error === null) return null;
	return <PartialError title={`Couldn’t load ${user.resourceName}`} error={error} onRetry={query.refetch} />;
}

/** Detaching the volume from a service or job, read with its run settings. */
export function useDetach(resource: Resource, env: Environment, onDone: () => Promise<void>) {
	const attach = useAttachVolume(resource, env.id);
	const description =
		resource.type === ResourceType.JOB
			? "Its runs no longer see the volume. The volume and its data are kept."
			: `${resource.name} redeploys without the volume, so a database would start empty. The volume and its data are kept.`;
	/** Resolves to whether it detached. */
	const detach = async () => {
		if (!(await attach.save(null))) return false;
		toast.success(`Detached from ${resource.name}`);
		await onDone();
		return true;
	};
	return { attach, label: `Detach from ${resource.name}`, description, detach };
}

function DetachFrom({ resource, env, onDone }: { resource: Resource; env: Environment; onDone: () => Promise<void> }) {
	const { activeOrgId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const { attach, label, description, detach } = useDetach(resource, env, onDone);
	const [confirming, setConfirming] = useState(false);
	const writes = activeOrgId !== null && holds(activeOrgId, resource.workspaceId, Scope.WRITE, resource.id);
	let blocked: string | null = null;
	if (!writes) blocked = NEEDS_WRITE;
	else if (resource.partial !== undefined)
		blocked = `loco.yaml manages ${resource.name}. Detach the volume in the file.`;
	else if (attach.pending) blocked = "Detaching";
	return (
		<>
			<DangerZone
				title={label}
				description={description}
				actionLabel={label}
				blockedReason={blocked}
				onAction={() => {
					setConfirming(true);
				}}
			/>
			{attach.error !== null && <Notice tone="bad">{attach.error}</Notice>}
			<ConfirmDialog
				open={confirming}
				title={`${label}?`}
				description={description}
				confirmLabel={label}
				confirmVariant="destructive"
				onConfirm={() => {
					setConfirming(false);
					void detach();
				}}
				onClose={() => {
					setConfirming(false);
				}}
			/>
		</>
	);
}

/** Detaching and deleting the volume. */
export function VolumeDanger({
	resource,
	env,
	user,
	deletion,
	deleting,
	canDelete,
	onDelete,
	onDetached,
}: {
	resource: Resource;
	env: Environment;
	user: VolumeUser | undefined;
	deletion: VolumeDeletion;
	deleting: boolean;
	canDelete: boolean;
	onDelete: () => void;
	onDetached: () => Promise<void>;
}) {
	const retention = useVolumeRetention();
	const holder = deleting ? undefined : user;
	let blocked: string | null = null;
	let description =
		deletion === "now"
			? "Delete the volume and its files right away. This can't be undone."
			: `Deletes the volume and its files. You can restore it for ${retention ?? "a limited time"}.`;
	if (holder !== undefined) {
		description = holder.detached
			? `${holder.resourceName} still runs a version with this volume. To free it, ${volumeFreeSteps(holder.resourceType)}.`
			: "A volume that a resource still uses cannot be deleted. Detach it first.";
		blocked = description;
	}
	if (!canDelete) blocked = NEEDS_ADMIN;
	return (
		<section aria-labelledby="volume-danger" className="flex flex-col gap-2.5">
			<h2 id="volume-danger" className="m-0 text-[18px] font-normal tracking-[-0.02em]">
				Danger zone
			</h2>
			{holder !== undefined && !holder.detached && <Detach user={holder} env={env} onDone={onDetached} />}
			<DangerZone
				title={`Delete ${resource.name}`}
				description={description}
				actionLabel={deleting ? "Delete now" : "Delete volume"}
				blockedReason={blocked}
				onAction={onDelete}
			/>
		</section>
	);
}
