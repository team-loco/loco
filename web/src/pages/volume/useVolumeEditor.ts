import { useState } from "react";
import { useQuery as useTanstackQuery, useQueryClient } from "@tanstack/react-query";
import { useQuery, useTransport } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { getResource, listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { useHeldRead } from "@/hooks/useHeldError";
import { createStorage } from "@/hooks/useStorageCreate";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { environmentStatus, failureNotice } from "@/lib/resource-status";
import {
	configuredVolume,
	fitsVolume,
	mountedVolume,
	mountPathError,
	mountUserError,
	sizeError,
	suggestedVolumeRegion,
	volumeState,
} from "@/lib/volume";
import { defaultVolumeName, filledVolumeName, mountChange, volumeNameError, type VolumeEdit } from "@/lib/volume-draft";
import { REFRESH_MS } from "@/pages/resource/model";

/** What a save does about a service's or job's volume. */
export interface VolumeSave {
	/** Creates the volume the save attaches, and resolves to its id. */
	create: (() => Promise<string>) | undefined;
	createdName: string | undefined;
	/** Set when the save attaches a volume; the region is unset until the volume has one. */
	attach: { region: string | undefined } | undefined;
	/** The region the service or job has to run once in to hold the volume it attaches. */
	moveTo: string | undefined;
	/** The attached volume growing. */
	grow: { volumeId: string; sizeGib: number; revision: bigint } | undefined;
}

/**
 * The volume a service or job has in an environment with the pending `edit` and `growth` applied: what the
 * fields show, what is wrong with them and what a save does.
 */
export function useVolumeEditor({
	resource,
	environmentId,
	env,
	edit: pending,
	growth,
}: {
	resource: Resource;
	environmentId: string;
	env: Environment | undefined;
	edit: VolumeEdit | undefined;
	/** The typed size of the attached volume. */
	growth: string | undefined;
}) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const mount = mountedVolume(resource, environmentId);
	const edit = mountChange(pending, mount);
	const mountedQuery = useQuery(
		getResource,
		{ key: { case: "resourceId", value: mount?.volumeId ?? "" } },
		{ enabled: mount !== undefined, refetchInterval: REFRESH_MS },
	);
	const mountedError = useHeldRead(mountedQuery);
	const mounted = mount === undefined ? undefined : mountedQuery.data?.resource;
	const list = useTanstackQuery({
		...useWorkspaceResourcesOptions(resource.workspaceId, ResourceType.VOLUME),
		enabled: edit !== undefined && edit !== null,
	});
	const listError = useHeldRead(list);
	const regionsQuery = useQuery(listRegions, { environmentId }, { enabled: environmentId !== "" });
	const regionsError = useHeldRead(regionsQuery);
	const configQuery = useQuery(getConfig, {});
	const configError = useHeldRead(configQuery);
	/** The name of the volume a save is creating, which is taken as soon as it exists. */
	const [creating, setCreating] = useState<string>();
	const attaching = edit ?? undefined;
	const namesNoNewVolume = attaching === undefined || attaching.source === "existing";
	if (creating !== undefined && namesNoNewVolume) setCreating(undefined);
	const defaultName = defaultVolumeName(resource.slug);
	const taken = useTakenKeys(resource.workspaceId, attaching === undefined ? [] : [attaching.name ?? defaultName], []);

	const configuration = resourceConfiguration(resource, environmentId);
	const regions = regionsQuery.data?.regions ?? [];
	const runsIn = configuredRegions(resource, environmentId);
	// A volume serves one service or job, and one being deleted takes none.
	const free = (list.data?.resources ?? []).filter((other) => {
		if (configuredVolume(other, environmentId) === undefined) return false;
		const state = volumeState(other, environmentId);
		const usedByOther = state?.usedBy !== undefined && state.usedBy.resourceId !== resource.id;
		return !usedByOther && state?.deleteAfter === undefined;
	});
	const source = attaching?.source ?? (free.length === 0 ? "new" : "existing");
	const creates = attaching !== undefined && source === "new";
	/** Whether the fields are those of the attached volume, whose name and region are fixed. */
	const keeps = mount !== undefined && (edit === undefined || edit?.volumeId === mount.volumeId);
	const volumeId = source === "existing" ? (attaching?.volumeId ?? "") : "";
	const picked = free.find((volume) => volume.id === volumeId);

	const name = attaching?.name ?? creating ?? filledVolumeName(defaultName, taken);
	const onlyRegion = runsIn.length === 1 ? (runsIn[0] ?? "") : "";
	const newRegion = suggestedVolumeRegion(regions, attaching?.region ?? onlyRegion);
	const pickedRegion = picked === undefined ? "" : (configuredVolume(picked, environmentId)?.region ?? "");
	const target = creates ? newRegion : pickedRegion;
	const mountedSize = mounted === undefined ? undefined : configuredVolume(mounted, environmentId)?.sizeGib;
	const savedSize = keeps ? mountedSize : undefined;
	const size = keeps ? (growth ?? savedSize?.toString() ?? "") : (attaching?.size ?? "");
	const minSize = mounted === undefined ? 1 : (volumeState(mounted, environmentId)?.minSizeGib ?? savedSize ?? 1);
	const path = attaching?.path ?? mount?.path ?? "";
	const user = attaching?.user ?? mount?.user?.toString() ?? "";

	const grows = keeps && growth !== undefined && growth !== savedSize?.toString();
	const nameProblem = volumeNameError(name, taken);
	const unpicked = source === "existing" && picked === undefined;
	const problems = {
		name: creates && name !== creating ? nameProblem : null,
		region: creates && newRegion === "" ? "Pick a region." : null,
		volume: attaching !== undefined && unpicked ? "Pick a volume." : null,
		size: creates ? sizeError(size) : grows ? sizeError(size, Math.max(1, minSize)) : null,
		path: attaching === undefined ? null : mountPathError(path),
		user: attaching === undefined ? null : mountUserError(user),
	};
	const noun = resource.type === ResourceType.JOB ? "job" : "service";
	const defaults = configQuery.data?.serviceDefaults;
	const placeable = target !== "" && defaults !== undefined;
	const moves = placeable && !fitsVolume(configuration?.spec, target, defaults) ? target : undefined;
	const attach = attaching === undefined || keeps ? undefined : { region: target === "" ? undefined : target };
	const restoring = mounted !== undefined && volumeState(mounted, environmentId)?.restoring === true;

	const plan = (): VolumeSave => {
		const revision = mounted === undefined ? 0n : (resourceConfiguration(mounted, environmentId)?.revision ?? 0n);
		return {
			create:
				creates && env !== undefined
					? async () => {
							setCreating(name);
							try {
								return await createStorage(transport, queryClient, resource.workspaceId, env, {
									name,
									description: "",
									spec: { case: "volume", value: { region: newRegion, sizeGib: Number(size) } },
								});
							} catch (err) {
								setCreating(undefined);
								throw err;
							}
						}
					: undefined,
			createdName: creates ? name.trim() : undefined,
			attach,
			moveTo: moves,
			grow: grows ? { volumeId: mount.volumeId, sizeGib: Number(size), revision } : undefined,
		};
	};

	const read = attaching === undefined ? null : (listError ?? configError);
	const loading = attaching !== undefined && (list.data === undefined || defaults === undefined);
	return {
		noun,
		mount,
		edit,
		/** The attached volume and whether it can be shown yet. */
		mounted,
		mountedError,
		retryMounted: mountedQuery.refetch,
		restoring,
		failed: mounted === undefined ? null : failureNotice(environmentStatus(mounted, environmentId)),
		configured: configuration !== undefined,
		loading,
		loadError: read,
		retryLoad: async () => {
			await Promise.all([list.refetch(), configQuery.refetch()]);
		},
		regions,
		regionsError,
		retryRegions: regionsQuery.refetch,
		noCluster: regionsQuery.data?.regions.length === 0,
		free,
		source,
		keeps,
		picked,
		volumeId,
		values: { name, region: newRegion, size, path, user },
		savedSize,
		/** The region of the volume the edit attaches, once picked. */
		target: target === "" ? undefined : target,
		attach,
		/** The region the attach moves the service or job to. */
		moveTo: moves,
		/** The regions the service or job stops running in to hold it. */
		leaves: moves === undefined ? [] : runsIn.filter((region) => region !== moves),
		problems,
		problem: Object.values(problems).find((message) => message !== null) ?? (loading ? "The volume must load" : null),
		plan,
		/** The name a summary shows. */
		name: attaching === undefined ? mounted?.name : creates ? name : picked?.name,
		attached: edit === undefined ? mount !== undefined : edit !== null,
	};
}

export type VolumeEditorState = ReturnType<typeof useVolumeEditor>;
