import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import {
	ResourceType,
	type JobActivity,
	type Resource,
	type ResourceOutputs,
	type VariableReference,
} from "@gen/loco/resource/v1/resource_pb";

import { configuredBucket } from "@/lib/bucket";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";

import { iconOf, type Boxes } from "./boxes";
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

/** A line from a resource to one its variables refer to. */
export interface MapEdge {
	from: string;
	to: string;
	references: VariableReference[];
	/** The caller's regions in which a reference has nothing to reach. */
	unresolved: string[];
}

export interface Graph {
	nodes: MapNode[];
	edges: MapEdge[];
}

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
	const bucketRegion = configuredBucket(resource, environmentId)?.region ?? "";
	const regions = bucketRegion === "" ? configuredRegions(resource, environmentId) : [bucketRegion];
	return { id: resource.id, resource, regions, status: nodeStatus(resource, environmentId, activity?.lastFinishedRun) };
}

/** The environment's resources and the references between those of them the caller can read. */
export function buildGraph(
	resources: readonly Resource[],
	outputs: readonly ResourceOutputs[],
	environmentId: string,
	activities: ReadonlyMap<string, JobActivity> = new Map(),
): Graph {
	const bySlug = new Map(
		resources.map((resource) => [resource.slug, mapNode(resource, environmentId, activities.get(resource.id))]),
	);
	const edges = outputs.flatMap((output) => {
		const target = bySlug.get(output.resourceSlug);
		if (target === undefined) return [];
		return output.usedBy.flatMap(({ resourceSlug, references }): MapEdge[] => {
			const caller = bySlug.get(resourceSlug);
			if (caller === undefined) return [];
			const unresolved = unresolvedRegions(caller, target, references);
			return [{ from: caller.id, to: target.id, references, unresolved }];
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
		.toSorted((a, b) => a.resource.name.localeCompare(b.resource.name, undefined, { numeric: true }));
	return { nodes, edges };
}

/** The graph with each service shown as the icon picked for it. */
export function withIcons({ nodes, edges }: Graph, boxes: Boxes): Graph {
	const shown = (node: MapNode) =>
		node.resource.type === ResourceType.SERVICE ? { ...node, icon: iconOf(boxes.get(node.id)) } : node;
	return { nodes: nodes.map(shown), edges };
}

/** Whether a node's name or type holds the filter text, and it runs in the region when one is picked. */
export function matchesFilter(node: MapNode, typeLabel: string, query: string, region: string): boolean {
	const text = query.trim().toLowerCase();
	const named = node.resource.name.toLowerCase().includes(text) || typeLabel.toLowerCase().includes(text);
	return named && (region === "" || node.regions.includes(region));
}
