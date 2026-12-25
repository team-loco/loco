import { ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { ArchiveIcon, BoxIcon, CirclePlayIcon, DatabaseIcon, ServerIcon } from "lucide-react";

import { resourceStatusStyle, type StatusStyle } from "@/components/design/StatusBadge";
import { environmentStatus } from "@/lib/resource-status";
import { TYPE_FILTERS } from "@/pages/resources/table";

import type { MapNode } from "./graph";

export function typeLabel(type: ResourceType): string {
	return TYPE_FILTERS.find((filter) => filter.type === type)?.label ?? "Resource";
}

export function TypeIcon({ type }: { type: ResourceType }) {
	switch (type) {
		case ResourceType.SERVICE:
			return <ServerIcon />;
		case ResourceType.JOB:
			return <CirclePlayIcon />;
		case ResourceType.BUCKET:
			return <ArchiveIcon />;
		case ResourceType.DATABASE:
			return <DatabaseIcon />;
		case ResourceType.CACHE:
		case ResourceType.QUEUE:
		case ResourceType.UNSPECIFIED:
			return <BoxIcon />;
	}
}

/** The status the Resources page shows for the node, and whether it needs attention. */
export function nodeStatus(node: MapNode, environmentId: string): StatusStyle & { unwell: boolean } {
	const status = environmentStatus(node.resource, environmentId)?.status;
	if (status === undefined) return { label: "Not deployed", glyph: "draft", unwell: false };
	return { ...resourceStatusStyle(status), unwell: status !== ResourceStatus.HEALTHY };
}
