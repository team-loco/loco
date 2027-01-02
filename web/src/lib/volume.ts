import type { VolumeMount, VolumeSpec } from "@gen/loco/deployment/v1/volume_pb";
import {
	RegionAvailability,
	type ListVolumeBackupsResponse,
	type RegionInfo,
	type RegionTarget,
	type Resource,
	type ResourceSpec,
	ResourceType,
	type VolumeState,
} from "@gen/loco/resource/v1/resource_pb";

import type { Fact } from "@/lib/facts";
import { resourceConfiguration } from "@/lib/resource-regions";

/** What a person can do to free a volume that an older version of a service or job still runs with. */
export function volumeFreeSteps(userType: ResourceType): string {
	if (userType === ResourceType.JOB) return "cancel the job's run, or delete the job";
	return "deploy a version that starts successfully, or delete the service";
}

/** The disk configuration of a volume in an environment. */
export function configuredVolume(resource: Resource, environmentId: string): VolumeSpec | undefined {
	const spec = resourceConfiguration(resource, environmentId)?.spec?.spec;
	return spec?.case === "volume" ? spec.value : undefined;
}

/** Who uses a volume in an environment and whether it is being deleted; undefined when the API said neither. */
export function volumeState(resource: Resource, environmentId: string): VolumeState | undefined {
	return resourceConfiguration(resource, environmentId)?.volume;
}

/** The volume a service or job mounts in an environment, as its stored run settings say. */
export function mountedVolume(resource: Resource, environmentId: string): VolumeMount | undefined {
	return resourceConfiguration(resource, environmentId)?.run?.volume;
}

/** The mount of a volume at a typed folder and user; an empty user runs as the image's own. */
export function volumeMount(volumeId: string, { path, user }: { path: string; user: string }) {
	return { volumeId, path, ...(user === "" ? {} : { user: BigInt(user) }) };
}

export function sizeLabel(sizeGib: number): string {
	return `${sizeGib.toLocaleString("en-US")} GiB`;
}

/** What a closed volume row shows: the name, size and folder of a volume as typed. */
export function volumeFacts({ name, sizeGib, path }: { name: string | undefined; sizeGib: string; path: string }) {
	const facts: Fact[] = [{ label: "Name", value: name === undefined || name === "" ? "Unnamed" : name }];
	if (WHOLE.test(sizeGib)) facts.push({ label: "Size", value: sizeLabel(Number(sizeGib)) });
	if (path !== "") facts.push({ label: "Folder", value: path });
	return facts;
}

const WHOLE = /^\d+$/;
const MAX_GIB = 2_147_483_647;

/** What is wrong with a typed size, which is a whole number of GiB of at least `min`. */
export function sizeError(text: string, min = 1): string | null {
	const size = Number(text);
	if (!WHOLE.test(text) || size > MAX_GIB) return "Enter a whole number of GiB.";
	if (size < min)
		return min === 1 ? "Enter at least 1 GiB." : `A disk never shrinks. Enter at least ${sizeLabel(min)}.`;
	return null;
}

/** What is wrong with the size typed for a volume restored from a backup of a volume of `min` GiB. */
export function restoreSizeError(text: string, min: number): string | null {
	const problem = sizeError(text);
	if (problem !== null) return problem;
	return Number(text) < min ? `Enter at least ${sizeLabel(min)}, the size of the volume this backup came from.` : null;
}

/** A region without backups sends no list for a volume it never copied. */
export function reportsNoBackups(response: ListVolumeBackupsResponse): boolean {
	const heard = response.regionReportedAt !== undefined;
	return response.backups === undefined && !response.enabled && heard;
}

/** Whether a volume has backups, or may have because its region hasn't told Loco. */
export function mayHaveBackups(response: ListVolumeBackupsResponse | undefined): boolean {
	const report = response?.backups;
	if (report === undefined) return response === undefined || !reportsNoBackups(response);
	return report.backups.length > 0 || report.runningSince !== undefined;
}

const MOUNT_PATH = /^(\/[^/:]+)+$/;
const DOT_SEGMENT = /\/\.\.?(\/|$)/;
const MAX_PATH = 1024;

/** The rule the API holds a mount path to. */
export function mountPathError(path: string): string | null {
	const wellFormed = MOUNT_PATH.test(path) && !DOT_SEGMENT.test(path);
	return path.length <= MAX_PATH && wellFormed
		? null
		: "Enter a folder path such as /data, with no : or .. and no / at the end.";
}

const MAX_USER = 65_535;

/** What is wrong with a typed user number; empty runs as the image's own user. */
export function mountUserError(text: string): string | null {
	if (text === "") return null;
	const user = Number(text);
	const inRange = user >= 1 && user <= MAX_USER;
	return WHOLE.test(text) && inRange ? null : "Enter a number from 1 to 65535, or leave it empty.";
}

export const USER_HINT =
	"The user number your image runs as, which owns the files. Use 999 for the official postgres and mongo images. Leave it empty for redis.";

export const DEPLOY_OUTAGE =
	"Each deploy has a short outage: Loco stops the running replica before it starts the new one.";

const GIB = 2n ** 30n;

/** Why a region can't take a new volume, in a few words; undefined when it can, or when nothing is known of it. */
export function volumeRegionNote(region: RegionInfo | undefined): string | undefined {
	if (region === undefined) return undefined;
	if (region.availability === RegionAvailability.OFFLINE) return "Offline";
	if (!region.volumes) return "Can't hold volumes";
	const free = region.volumeLargestFreeBytes;
	return free !== undefined && free < GIB ? "No room for volumes" : undefined;
}

/** `wanted` where the region list holds it and it can take a new volume, else none. */
export function suggestedVolumeRegion(regions: readonly RegionInfo[], wanted: string): string {
	return regions.some((info) => info.region === wanted && volumeRegionNote(info) === undefined) ? wanted : "";
}

/** The largest volume a region has room for, when it says. */
export function largestVolumeGib(region: RegionInfo | undefined): number | undefined {
	const free = region?.volumeLargestFreeBytes;
	return free === undefined || free < GIB ? undefined : Number(free / GIB);
}

/** The replica counts the API gives a region that sets none. */
export interface ReplicaDefaults {
	minReplicas: number;
	maxReplicas: number;
}

function runsOneReplica(target: RegionTarget, defaults: ReplicaDefaults): boolean {
	const min = target.minReplicas || defaults.minReplicas;
	const max = target.maxReplicas || Math.max(defaults.maxReplicas, min);
	const fixed = min === 1 && max === 1;
	return fixed && target.scalers?.enabled !== true;
}

/**
 * Whether a volume in `region` can be attached without moving the service or job: it is stopped, or it
 * runs in that region only, a service as one replica.
 */
export function fitsVolume(spec: ResourceSpec | undefined, region: string, defaults: ReplicaDefaults): boolean {
	const value = spec?.spec;
	if (value?.case !== "service" && value?.case !== "job") return false;
	const [only, ...others] = Object.entries(value.value.regions).filter(([, target]) => target.enabled);
	if (only === undefined) return true;
	if (others.length > 0 || only[0] !== region) return false;
	return value.case === "job" || runsOneReplica(only[1], defaults);
}
