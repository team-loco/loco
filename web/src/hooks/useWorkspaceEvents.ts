import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listEvents } from "@gen/loco/event/v1/event-EventService_connectquery";
import type { Event } from "@gen/loco/event/v1/event_pb";
import { keepPreviousData } from "@tanstack/react-query";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { runtimeEvent, type RuntimeEvent } from "@/lib/runtime-events";
import { msToTimestamp } from "@/lib/time";

// The events one page holds; the API's largest page.
const EVENTS_PAGE = 200;

export interface WorkspaceEventWithResource extends RuntimeEvent {
	resourceId: string;
	resourceName: string;
}

/** The events of `types` in the active environment, newest first, a page at a time. */
export function useWorkspaceEventPages(
	workspaceId: string,
	{ types, resourceIds, startMs, endMs }: { types: string[]; resourceIds?: string[]; startMs?: number; endMs?: number },
	enabled = true,
) {
	const { activeOrgId } = useOrgWorkspace();
	const { active } = useEnvironments(enabled);
	const query = useInfiniteQuery(
		listEvents,
		{
			orgId: activeOrgId ?? "",
			workspaceId,
			environmentId: active?.id ?? "",
			types,
			resourceIds: resourceIds ?? [],
			readableResources: true,
			pageSize: EVENTS_PAGE,
			pageToken: "",
			...(startMs === undefined ? {} : { startTime: msToTimestamp(startMs) }),
			...(endMs === undefined ? {} : { endTime: msToTimestamp(endMs) }),
		},
		{
			enabled:
				enabled &&
				activeOrgId !== null &&
				workspaceId !== "" &&
				active !== undefined &&
				(resourceIds === undefined || resourceIds.length > 0),
			placeholderData: keepPreviousData,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	const events: Event[] = (query.data?.pages ?? []).flatMap((page) => page.events);
	return { query, events };
}

/** The events whose resource has a name; events of a deleted resource have none to show. */
export function namedEvents(events: readonly Event[]): WorkspaceEventWithResource[] {
	return events
		.filter((event) => event.resourceName !== "")
		.map((event) => ({ ...runtimeEvent(event), resourceId: event.resourceId, resourceName: event.resourceName }));
}
