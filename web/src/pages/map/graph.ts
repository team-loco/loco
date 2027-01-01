import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import {
	ResourceType,
	type JobActivity,
	type Resource,
	type ResourceOutputs,
	type VariableReference,
} from "@gen/loco/resource/v1/resource_pb";

import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { environmentDomain } from "@/lib/resource-status";
import { storedRegion } from "@/lib/stored-region";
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

/** A line from a service or job to the volume it uses. */
export interface VolumeEdge extends Ends {
	kind: "volume";
}

/** The lines that stand for what is configured, whichever calls are seen. */
export type ConfiguredEdge = VariableEdge | VolumeEdge;

export type MapEdge = ConfiguredEdge | TrafficEdge;

/** Whether something is wrong along a line, which draws it red. */
export const isBad = (edge: MapEdge) => edge.kind === "variables" && edge.unresolved.length > 0;

export interface Graph<E extends MapEdge = MapEdge> {
	nodes: MapNode[];
	edges: E[];
}

/** The calls seen, with the lines to volumes, which no call is seen along. */
export function trafficWithVolumes(configured: readonly ConfiguredEdge[], calls: readonly TrafficEdge[]): MapEdge[] {
	return [...calls, ...configured.filter((edge) => edge.kind === "volume")];
}

/** The dash pattern of each kind of line that isn't solid. */
export const DASHES: Partial<Record<string, string>> = { unresolved: "5 4", volume: "2 4" };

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

function mapNode(resource: Resource, environmentId: string, activity: JobActivity | undefined): MapNode {
	const stored = storedRegion(resource, environmentId) ?? "";
	const regions = stored === "" ? configuredRegions(resource, environmentId) : [stored];
	return { id: resource.id, resource, regions, status: nodeStatus(resource, environmentId, activity?.lastFinishedRun) };
}

/** The environment's resources and the references between those of them the caller can read. */
export function buildGraph(
	resources: readonly Resource[],
	outputs: readonly ResourceOutputs[],
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity> = new Map(),
): Graph<ConfiguredEdge> {
	const bySlug = new Map(
		resources.map((resource) => [resource.slug, mapNode(resource, environmentId, activities.get(resource.id))]),
	);
	const reads = outputs.flatMap((output) => {
		const target = bySlug.get(output.resourceSlug);
		if (target === undefined) return [];
		return output.usedBy.flatMap(({ resourceSlug, references }): VariableEdge[] => {
			const caller = bySlug.get(resourceSlug);
			if (caller === undefined) return [];
			const unresolved = unresolvedRegions(caller, target, references);
			return [{ kind: "variables" as const, from: caller.id, to: target.id, references, unresolved }];
		});
	});
	const byId = new Set([...bySlug.values()].map(({ id }) => id));
	const uses = resources.flatMap((volume): VolumeEdge[] => {
		const user = volumeState(volume, environmentId)?.usedBy?.resourceId;
		return user !== undefined && byId.has(user) ? [{ kind: "volume", from: user, to: volume.id }] : [];
	});
	const edges = [...reads, ...uses];
	const linked = new Set(edges.flatMap((edge) => [edge.from, edge.to]));
	const nodes = [...bySlug.values()]
		.filter(({ id, resource }) => {
			const unconfigured = resource.environments.length === 0;
			const configured = resourceConfiguration(resource, environmentId) !== undefined;
			const belongs = unconfigured || configured;
			return belongs || linked.has(id);
		})
		.toSorted((a, b) => a.resource.name.localeCompare(b.resource.name, undefined, { numeric: true }));
	return { nodes, edges };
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

/** Whether a node's name or type holds the filter text, and it runs in one of the picked regions (none picked: any). */
export function matchesFilter(node: MapNode, typeLabel: string, query: string, regions: readonly string[]): boolean {
	const text = query.trim().toLowerCase();
	const named = node.resource.name.toLowerCase().includes(text) || typeLabel.toLowerCase().includes(text);
	const inPickedRegions = regions.length === 0 || regions.some((region) => node.regions.includes(region));
	return named && inPickedRegions;
}
