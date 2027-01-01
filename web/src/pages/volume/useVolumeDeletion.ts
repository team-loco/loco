import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { EnvironmentKind, type Environment } from "@gen/loco/environment/v1/environment_pb";
import { deleteVolume, restoreVolume } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { withCode } from "@/components/design/InlineCode";
import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";
import { toastConnectError } from "@/lib/error-handler";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { volumeState } from "@/lib/volume";

import type { VolumeDeletion } from "./DeleteVolumeDialog";

/**
 * Deletes and restores a volume in one environment; `onChanged` reads what the page shows again.
 * `deletion` is what the next delete does: a preview's volume and one already being deleted go at once.
 */
export function useVolumeDeletion(resource: Resource, env: Environment | undefined, onChanged?: () => Promise<void>) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const pref = useTimePreferences();
	const remove = useMutation(deleteVolume);
	const restore = useMutation(restoreVolume);
	const environmentId = env?.id ?? "";
	const deleting = volumeState(resource, environmentId)?.deleteAfter !== undefined;
	const deletion: VolumeDeletion = deleting || env?.kind === EnvironmentKind.PREVIEW ? "now" : "retained";

	const changed = async () => {
		await invalidateWorkspaceResources(queryClient, transport, resource.workspaceId);
		await onChanged?.();
	};

	/** Resolves to whether the delete went through. */
	const confirmDelete = async (): Promise<boolean> => {
		try {
			const { deleteAfter } = await remove.mutateAsync({
				resourceId: resource.id,
				environmentId,
				confirmSlug: resource.slug,
				skipRetention: deleting,
			});
			const until = maybeTsMs(deleteAfter);
			toast.success(
				until === undefined
					? withCode`Deleted ${resource.name}`
					: withCode`Deleting ${resource.name}. You can restore it until ${formatDateTime(until, false, false, pref)}.`,
			);
			await changed();
			return true;
		} catch (err) {
			toastConnectError(err, "Failed to delete the volume");
			await changed();
			return false;
		}
	};

	const confirmRestore = async () => {
		try {
			await restore.mutateAsync({ resourceId: resource.id, environmentId });
			toast.success(withCode`Restored ${resource.name}`);
		} catch (err) {
			toastConnectError(err, "Failed to restore the volume");
		}
		await changed();
	};

	return {
		deletion,
		confirmDelete,
		confirmRestore,
		deletePending: remove.isPending,
		restorePending: restore.isPending,
	};
}
