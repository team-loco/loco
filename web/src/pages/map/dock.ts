import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { configuredVolume, fitsVolume, volumeState, type ReplicaDefaults } from "@/lib/volume";

import type { MapNode } from "./graph";

/** A volume picked up on the map, with the box it is docked under. */
export interface HeldVolume {
	volume: Resource;
	holder: MapNode | undefined;
}

/** What a box says while a volume is held, and whether a drop on it attaches the volume. */
export interface Verdict {
	allowed: boolean;
	label: string;
}

const refused = (label: string): Verdict => ({ allowed: false, label });

/** The verdict of a box for a held volume; undefined for one that never takes a volume. */
export function verdict(node: MapNode, held: HeldVolume, environmentId: string): Verdict | undefined {
	const { resource } = node;
	if (resource.type !== ResourceType.SERVICE && resource.type !== ResourceType.JOB) return undefined;
	if (held.holder?.id === node.id) return refused("Docked here");
	if (held.holder !== undefined) return refused("Detach it first");
	const runningWith = volumeState(held.volume, environmentId)?.usedBy;
	if (runningWith !== undefined) return refused(`${runningWith.resourceName} still runs with it`);
	if (resource.partial !== undefined) return refused("Set in loco.yaml");
	if (resourceConfiguration(resource, environmentId) === undefined) return refused("Not in this environment");
	if (node.volume !== undefined) return refused("Has a volume");
	const running = configuredRegions(resource, environmentId);
	const region = configuredVolume(held.volume, environmentId)?.region ?? "";
	if (running.length > 0 && !running.includes(region)) return refused("Other region");
	return { allowed: true, label: `Attach to ${resource.name}` };
}

/** What attaching a volume changes of the service or job that takes it. */
export function attachChange(resource: Resource, volume: Resource, environmentId: string, defaults: ReplicaDefaults) {
	const configuration = resourceConfiguration(resource, environmentId);
	const region = configuredVolume(volume, environmentId)?.region ?? "";
	const running = configuredRegions(resource, environmentId);
	const fits = fitsVolume(configuration?.spec, region, defaults);
	return {
		region,
		stopped: running.length === 0,
		/** The regions the resource leaves. */
		leaves: running.filter((name) => name !== region),
		/** The region to save the resource into, when its settings don't fit the volume. */
		moveTo: fits ? undefined : region,
	};
}
