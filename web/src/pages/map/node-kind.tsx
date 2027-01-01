import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import {
	ArchiveIcon,
	BoxIcon,
	CirclePlayIcon,
	DatabaseIcon,
	HardDriveIcon,
	ServerIcon,
	type LucideIcon,
} from "lucide-react";

import type { StatusStyle } from "@/components/design/StatusBadge";
import { rowStatus, troubledRegions } from "@/pages/resources/row-status";
import { TYPE_FILTERS } from "@/pages/resources/table";

import type { MapNode } from "./graph";
import { SERVICE_ICONS } from "./icons";

/** What a node is: the kind its icon stands for, or its resource's type. */
export function nodeLabel({ resource: { type }, icon }: MapNode): string {
	const picked = SERVICE_ICONS.find((kind) => kind.icon === icon);
	if (picked !== undefined) return picked.label;
	return TYPE_FILTERS.find((filter) => filter.type === type)?.label ?? "Resource";
}

const TYPE_ICON: Record<ResourceType, LucideIcon> = {
	[ResourceType.SERVICE]: ServerIcon,
	[ResourceType.JOB]: CirclePlayIcon,
	[ResourceType.BUCKET]: ArchiveIcon,
	[ResourceType.DATABASE]: DatabaseIcon,
	[ResourceType.CACHE]: BoxIcon,
	[ResourceType.VOLUME]: HardDriveIcon,
	[ResourceType.QUEUE]: BoxIcon,
	[ResourceType.UNSPECIFIED]: BoxIcon,
};

export function NodeIcon({ node: { resource, icon } }: { node: MapNode }) {
	const picked = SERVICE_ICONS.find((kind) => kind.icon === icon);
	const Icon = picked?.Icon ?? TYPE_ICON[resource.type];
	return <Icon className={picked?.color} />;
}

export type NodeStatus = StatusStyle & {
	unwell: boolean;
	/** The regions behind the problem, when it is not all of them. */
	troubled: string[];
};

const JOB_TROUBLE = new Set<StatusStyle["glyph"]>(["err", "warn", "off"]);

/** The status the Resources page shows for a resource, and whether it needs attention. */
export function nodeStatus(resource: Resource, environmentId: string, lastRun?: JobRun): NodeStatus | undefined {
	const style = rowStatus(resource, environmentId, lastRun);
	if (style === undefined) return undefined;
	// A job that is running, waiting or paused is as it should be.
	const unwell = resource.type === ResourceType.JOB ? JOB_TROUBLE.has(style.glyph) : style.glyph !== "ok";
	return { ...style, unwell, troubled: troubledRegions(resource, environmentId, lastRun) };
}
