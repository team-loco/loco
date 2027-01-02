import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useOrgLimitDetails } from "@/hooks/useOrgLimits";
import { largestVolumeGib } from "@/lib/volume";

/** The most GiB a volume of `currentSizeGib` (0 when new) can have, as far as the API says. */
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
