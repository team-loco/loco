import { ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { ArchiveIcon, BoxIcon, CirclePlayIcon, DatabaseIcon, ServerIcon } from "lucide-react";

import { resourceStatusStyle, type StatusStyle } from "@/components/design/StatusBadge";
import { configuredJob, isManualJob } from "@/lib/job";
import { environmentStatus } from "@/lib/resource-status";
import { JOB_STATE_STYLE, jobSnapshot, jobState } from "@/pages/job/state";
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

/** The status the Resources page shows for the node, and whether it needs attention; a bucket has none. */
export function nodeStatus(node: MapNode, environmentId: string): (StatusStyle & { unwell: boolean }) | undefined {
	const environment = environmentStatus(node.resource, environmentId);
	if (node.resource.type === ResourceType.JOB) {
		const job = configuredJob(node.resource, environmentId);
		const schedule = job?.schedule ?? "";
		const paused = job?.paused === true && !isManualJob(schedule);
		const { actives, last } = jobSnapshot(environment);
		const state = jobState(paused, actives, last, schedule);
		return { ...JOB_STATE_STYLE[state], unwell: state === "failing" };
	}
	const status = environment?.status;
	if (node.resource.type === ResourceType.BUCKET && status === undefined) return undefined;
	if (status === undefined) return { label: "Not deployed", glyph: "draft", unwell: false };
	return { ...resourceStatusStyle(status), unwell: status !== ResourceStatus.HEALTHY };
}
