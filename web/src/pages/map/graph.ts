import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import {
	ResourceType,
	type AttachedVolume,
	type JobActivity,
	type Resource,
	type ResourceOutputs,
	type VariableReference,
} from "@gen/loco/resource/v1/resource_pb";

import { configuredRegions, resourceConfiguration, storedRegion } from "@/lib/resource-regions";
import { environmentDomain, environmentStatus } from "@/lib/resource-status";
import { volumeState } from "@/lib/volume";

import { iconOf, INTERNET, type Boxes } from "./boxes";
import { nodeStatus, type NodeStatus } from "./node-kind";

export interface MapNode {
	id: string;
	resource: Resource;
	/** The regions the resource is configured to run in. */
	regions: string[];
	status?: NodeStatus | undefined;
	/** What a service is shown as. */
	icon?: ServiceMapIcon | undefined;
	/** The volume docked under the box. */
	volume?: AttachedVolume | undefined;
	/** A redeploy has stopped the replica that has the volume, and the new one isn't ready. */
	stopped?: boolean;
}

interface Ends {
	from: string;
	to: string;
}

/** A line from a resource to one its variables refer to. */
export interface VariableEdge extends Ends {
	kind: "variables";
	references: VariableReference[];
	/** The caller's regions in which a reference has nothing to reach. */
	unresolved: string[];
}

/** A line from a caller, a resource or the internet, to a resource it was seen calling. */
export interface TrafficEdge extends Ends {
	kind: "traffic";
}

export type MapEdge = VariableEdge | TrafficEdge;

/** Whether something is wrong along a line, which draws it red. */
export const isBad = (edge: MapEdge) => edge.kind === "variables" && edge.unresolved.length > 0;

export interface Graph<E extends MapEdge = MapEdge> {
	nodes: MapNode[];
	edges: E[];
}

/** The dash pattern of each kind of line that isn't solid. */
export const DASHES: Partial<Record<string, string>> = { unresolved: "5 4" };

/** Outputs that name the bare service, which resolves only inside one region's cluster. */
const PRIVATE_KEYS = new Set(["PRIVATE_HOST", "PRIVATE_URL"]);

export function unresolvedRegions(
	caller: MapNode,
	target: MapNode,
	references: readonly VariableReference[],
): string[] {
	if (!references.some((reference) => PRIVATE_KEYS.has(reference.key))) return [];
	return caller.regions.filter((region) => !target.regions.includes(region));
}

/** Whether a region that served before has no ready replica while it deploys. */
function redeploying(resource: Resource, environmentId: string): boolean {
	const regions = environmentStatus(resource, environmentId)?.regions ?? [];
	return regions.some(
		(region) =>
			region.placementStatus === PlacementStatus.DEPLOYING &&
			region.readyReplicas === 0 &&
			region.lastGoodDeploymentId !== "",
	);
}

function mapNode(resource: Resource, environmentId: string, activity: JobActivity | undefined): MapNode {
	const stored = storedRegion(resource, environmentId) ?? "";
	const regions = stored === "" ? configuredRegions(resource, environmentId) : [stored];
	const volume = resourceConfiguration(resource, environmentId)?.attachedVolume;
	const status = nodeStatus(resource, environmentId, activity?.lastFinishedRun);
	const stopped = volume !== undefined && redeploying(resource, environmentId);
	return { id: resource.id, resource, regions, status, volume, stopped };
}

/** The environment's resources but its volumes, and the references between those of them the caller can read. */
export function buildGraph(
	resources: readonly Resource[],
	outputs: readonly ResourceOutputs[],
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity> = new Map(),
): Graph<VariableEdge> {
	const bySlug = new Map(
		resources
			.filter((resource) => resource.type !== ResourceType.VOLUME)
			.map((resource) => [resource.slug, mapNode(resource, environmentId, activities.get(resource.id))]),
	);
	const edges = outputs.flatMap((output) => {
		const target = bySlug.get(output.resourceSlug);
		if (target === undefined) return [];
		return output.usedBy.flatMap(({ resourceSlug, references }): VariableEdge[] => {
			const caller = bySlug.get(resourceSlug);
			if (caller === undefined) return [];
			const unresolved = unresolvedRegions(caller, target, references);
			return [{ kind: "variables" as const, from: caller.id, to: target.id, references, unresolved }];
		});
	});
	const linked = new Set(edges.flatMap((edge) => [edge.from, edge.to]));
	const nodes = [...bySlug.values()]
		.filter(({ id, resource }) => {
			const unconfigured = resource.environments.length === 0;
			const configured = resourceConfiguration(resource, environmentId) !== undefined;
			const belongs = unconfigured || configured;
			return belongs || linked.has(id);
		})
		.toSorted(byName);
	return { nodes, edges };
}

const byName = (a: { resource: Resource }, b: { resource: Resource }) =>
	a.resource.name.localeCompare(b.resource.name, undefined, { numeric: true });

/** The environment's volumes that nothing has attached, for the shelf. */
export function spareVolumes(resources: readonly Resource[], environmentId: string): Resource[] {
	const attached = new Set(
		resources.map((resource) => resourceConfiguration(resource, environmentId)?.attachedVolume?.volumeId),
	);
	const listed = new Set(resources.map(({ id }) => id));
	return resources
		.filter((resource) => resource.type === ResourceType.VOLUME && !attached.has(resource.id))
		.filter((resource) => resourceConfiguration(resource, environmentId) !== undefined)
		.filter((resource) => {
			// A holder the caller can't read keeps the volume off the shelf.
			const holder = volumeState(resource, environmentId)?.usedBy;
			return holder === undefined || listed.has(holder.resourceId);
		})
		.map((resource) => ({ resource }))
		.toSorted(byName)
		.map(({ resource }) => resource);
}

/** The graph with each service shown as the icon picked for it. */
export function withIcons<E extends MapEdge>({ nodes, edges }: Graph<E>, boxes: Boxes): Graph<E> {
	const shown = (node: MapNode) =>
		node.resource.type === ResourceType.SERVICE ? { ...node, icon: iconOf(boxes.get(node.id)) } : node;
	return { nodes: nodes.map(shown), edges };
}

/** The services with a public address in the environment, which the internet can call. */
export function publicIds(nodes: readonly MapNode[], environmentId: string): string[] {
	return nodes
		.filter(({ resource }) => resource.type === ResourceType.SERVICE)
		.filter(({ resource }) => environmentDomain(resource, environmentId) !== null)
		.map(({ id }) => id);
}

/** The name of each box on the map, under its ID. The Internet has one while a service is public. */
export function boxNames(nodes: readonly MapNode[], environmentId: string): ReadonlyMap<string, string> {
	const names = new Map(nodes.map(({ id, resource }) => [id, resource.name]));
	return publicIds(nodes, environmentId).length === 0 ? names : names.set(INTERNET, "Internet");
}

/** Whether a node's name, type or volume holds the filter text, and it runs in one of the picked regions (none picked: any). */
export function matchesFilter(node: MapNode, typeLabel: string, query: string, regions: readonly string[]): boolean {
	const text = query.trim().toLowerCase();
	const words = [node.resource.name, typeLabel, node.volume?.volumeName ?? ""];
	const named = words.some((word) => word.toLowerCase().includes(text));
	const inPickedRegions = regions.length === 0 || regions.some((region) => node.regions.includes(region));
	return named && inPickedRegions;
}
