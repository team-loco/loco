import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useOrgLimitDetails } from "@/hooks/useOrgLimits";
import { largestVolumeGib } from "@/lib/volume";

/**
 * The largest size in GiB the volume can have: the smallest of the organization's storage left and the region's
 * room, where the API tells them. `currentSizeGib` is the size it has now, 0 for a new volume.
 */
export function useLargestVolume(region: RegionInfo | undefined, currentSizeGib = 0): number | undefined {
	const { activeOrgId } = useOrgWorkspace();
	const details = useOrgLimitDetails(activeOrgId ?? "");
	const bounds: number[] = [];
	const perVolume = details?.limits?.maxVolumeSizeGib;
	if (perVolume !== undefined) bounds.push(perVolume);
	const total = details?.limits?.volumeStorageGib;
	if (details !== undefined && total !== undefined) bounds.push(total - Number(details.volumeSizeGib) + currentSizeGib);
	const room = largestVolumeGib(region);
	if (room !== undefined) bounds.push(currentSizeGib + room);
	return bounds.length === 0 ? undefined : Math.max(currentSizeGib, Math.min(...bounds));
}
