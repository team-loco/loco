import { createConnectQueryKey, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { getResource, updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import type { VolumeEdit } from "@/lib/volume-draft";

import { folderRefusal } from "./useAttachVolume";
import type { VolumeSave } from "./useVolumeEditor";

/** The mount an edit stores; undefined detaches. */
export function mountOf(edit: VolumeEdit | undefined) {
	if (edit?.volumeId === undefined) return undefined;
	const { volumeId, path, user } = edit;
	return { volumeId, path, ...(user === "" ? {} : { user: BigInt(user) }) };
}

/** The steps of a save of a service's or job's settings that touch its volume, and what the last one left. */
export function useVolumeSave() {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const { mutateAsync: update } = useMutation(updateResource);
	const [refusedFolder, setRefusedFolder] = useState<{ path: string; message: string } | null>(null);
	/** The volume the last save created and could not attach. */
	const [leftover, setLeftover] = useState<string | null>(null);

	return {
		refusedFolder,
		leftover,
		reset: () => {
			setRefusedFolder(null);
			setLeftover(null);
		},
		grow: async ({ volumeId, sizeGib, revision }: NonNullable<VolumeSave["grow"]>, environmentId: string) => {
			try {
				await update({ resourceId: volumeId, environmentId, volumeSizeGib: sizeGib, revision });
			} finally {
				await queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: getResource, transport, cardinality: "finite" }),
				});
			}
		},
		/** Creates the volume the save attaches, and resolves to the edit that picks it. */
		create: async ({ create }: VolumeSave, edit: NonNullable<VolumeEdit>) => {
			if (create === undefined) return edit;
			const volumeId = await create();
			return { ...edit, source: "existing" as const, volumeId };
		},
		/** Records what a failed attach leaves behind, and returns the error to report. */
		refused: (error: unknown, { createdName }: VolumeSave, path: string): unknown => {
			if (createdName !== undefined) setLeftover(createdName);
			const message = folderRefusal(error);
			if (message === undefined) return error;
			setRefusedFolder({ path, message });
			return new Error(message, { cause: error });
		},
	};
}
