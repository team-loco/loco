import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { ArchiveIcon, BoxIcon, CirclePlayIcon, DatabaseIcon, ServerIcon, type LucideIcon } from "lucide-react";

import type { StatusStyle } from "@/components/design/StatusBadge";
import { rowStatus, troubledRegions } from "@/pages/resources/row-status";
import { TYPE_FILTERS } from "@/pages/resources/table";

export function typeLabel(type: ResourceType): string {
	return TYPE_FILTERS.find((filter) => filter.type === type)?.label ?? "Resource";
}

const TYPE_ICON: Record<ResourceType, LucideIcon> = {
	[ResourceType.SERVICE]: ServerIcon,
	[ResourceType.JOB]: CirclePlayIcon,
	[ResourceType.BUCKET]: ArchiveIcon,
	[ResourceType.DATABASE]: DatabaseIcon,
	[ResourceType.CACHE]: BoxIcon,
	[ResourceType.QUEUE]: BoxIcon,
	[ResourceType.UNSPECIFIED]: BoxIcon,
};

export function TypeIcon({ type }: { type: ResourceType }) {
	const Icon = TYPE_ICON[type];
	return <Icon />;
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
