import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { listActivity, queryActivityBuckets } from "@gen/loco/activity/v1/activity-ActivityService_connectquery";
import { EventService, type Event } from "@gen/loco/event/v1/event_pb";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useState } from "react";

import { followEvents } from "@/lib/follow-events";
import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";

const DEPLOY_EVENT_TYPES = [
	"deployment.created",
	"deployment.ready",
	"deployment.failed",
	"deployment.canceled",
	"resource.degraded",
];
/**
 * Streams the environment's deployment events from the position the history ended at, while the tab is visible,
 * and hands each batch to `onEvents`. Each batch refetches the deployment and activity reads on screen and turns the result on,
 * so the shell starts reading deployments only once one changes; a new deployment also refetches the resource
 * list, for its name, and the environment list, for which environments can be deleted.
 * A tab that becomes visible again reads that position anew, then refetches the deployments once to catch up.
 */
export function useDeployEvents(
	orgId: string | null,
	workspaceId: string | null,
	environmentId: string | undefined,
	onEvents: (events: readonly Event[]) => void,
): boolean {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [heard, setHeard] = useState(false);
	const handle = useEffectEvent(onEvents);
	useEffect(() => {
		if (orgId === null || workspaceId === null || environmentId === undefined) return;
		const client = createClient(EventService, transport);
		const refetch = (events: readonly Event[]) => {
			setHeard(true);
			void queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listDeployments, cardinality: "finite" }),
			});
			void queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: listActivity, cardinality: "finite" }),
			});
			void queryClient.invalidateQueries({
				queryKey: createConnectQueryKey({ schema: queryActivityBuckets, cardinality: "finite" }),
			});
			if (events.some((e) => e.type === "deployment.created")) {
				void invalidateWorkspaceResources(queryClient, transport, workspaceId);
				void queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: listEnvironments, input: { workspaceId }, cardinality: "finite" }),
				});
			}
		};
		let abort: AbortController | null = null;
		const open = (catchUp: boolean) => {
			abort = new AbortController();
			const scope = { orgId, workspaceId, environmentId, readableResources: true };
			let boundary = "";
			let reads = 0;
			void followEvents(
				async function* (cursor, signal) {
					if (boundary === "") {
						const retried = reads++ > 0;
						boundary = (await client.listEvents({ ...scope, pageSize: 1 }, { signal })).streamCursor;
						if (catchUp || retried) refetch([]);
					}
					yield* client.streamEvents({ ...scope, types: DEPLOY_EVENT_TYPES, cursor: cursor || boundary }, { signal });
				},
				(events) => {
					handle(events);
					refetch(events);
				},
				abort.signal,
			);
		};
		const close = () => {
			abort?.abort();
			abort = null;
		};
		// A hidden tab holds no stream; on return it streams from then on and refetches what changed meanwhile.
		const onVisibility = () => {
			if (document.hidden) {
				close();
				return;
			}
			if (abort !== null) return;
			open(true);
		};
		if (!document.hidden) open(false);
		document.addEventListener("visibilitychange", onVisibility);
		return () => {
			close();
			document.removeEventListener("visibilitychange", onVisibility);
		};
	}, [orgId, workspaceId, environmentId, transport, queryClient]);
	return heard;
}
