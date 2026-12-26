import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { ArchiveIcon, BoxIcon, CirclePlayIcon, DatabaseIcon, ServerIcon, type LucideIcon } from "lucide-react";

import { resourceStatusStyle, type StatusStyle } from "@/components/design/StatusBadge";
import { environmentStatus } from "@/lib/resource-status";
import { rowStatus } from "@/pages/resources/row-status";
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
	/** The regions with a problem, when the others are fine. */
	troubled: string[];
};

const REGION_TROUBLE = new Set<StatusStyle["glyph"]>(["err", "warn"]);

function troubledRegions(resource: Resource, environmentId: string): string[] {
	const regions = environmentStatus(resource, environmentId)?.regions ?? [];
	const troubled = regions.filter(({ status }) => REGION_TROUBLE.has(resourceStatusStyle(status).glyph));
	if (troubled.length === regions.length) return [];
	return troubled.map(({ region }) => region).toSorted();
}

const JOB_TROUBLE = new Set<StatusStyle["glyph"]>(["err", "warn", "off"]);

/** The status the Resources page shows for a resource, and whether it needs attention. */
export function nodeStatus(resource: Resource, environmentId: string, lastRun?: JobRun): NodeStatus | undefined {
	const style = rowStatus(resource, environmentId, lastRun);
	if (style === undefined) return undefined;
	// A job that is running, waiting or paused is as it should be.
	const unwell = resource.type === ResourceType.JOB ? JOB_TROUBLE.has(style.glyph) : style.glyph !== "ok";
	return { ...style, unwell, troubled: troubledRegions(resource, environmentId) };
}
