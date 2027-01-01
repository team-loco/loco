import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { listEnvironments } from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { EventService, type Event } from "@gen/loco/event/v1/event_pb";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useState } from "react";

import { NEW_ROWS_CHECK_MS, NEW_ROWS_PAGE_SIZE, readNewRows } from "@/hooks/useNewRows";
import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";

const DEPLOY_EVENT_TYPES = [
	"deployment.created",
	"deployment.ready",
	"deployment.failed",
	"deployment.canceled",
	"resource.degraded",
];
/**
 * Checks for the environment's new deployment events while the tab is visible and hands them to `onEvents`, oldest
 * first. New events refetch the deployment lists on screen and turn the result on, so the shell starts reading
 * deployments only once one changes; a new deployment also refetches the resource list, for its name, and the
 * environment list, for which environments can be deleted.
 * A tab that becomes visible again starts from that moment and refetches the deployments once to catch up. A failed
 * check is repeated at the next one.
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
			if (events.some((e) => e.type === "deployment.created")) {
				void invalidateWorkspaceResources(queryClient, transport, workspaceId);
				void queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: listEnvironments, input: { workspaceId }, cardinality: "finite" }),
				});
			}
		};
		const scope = { orgId, workspaceId, environmentId, readableResources: true };
		let cursor = "";
		// Whether deployments may have changed between the lists on screen and the next cursor.
		let missed = document.hidden;
		let request: AbortController | null = null;
		const check = async () => {
			if (document.hidden || request !== null) return;
			const started = new AbortController();
			request = started;
			const first = cursor === "";
			try {
				const pages = first
					? [await client.listEvents({ ...scope, pageSize: 1, includeFollowCursor: true }, { signal: started.signal })]
					: await readNewRows(
							cursor,
							async (followCursor) =>
								await client.listEvents(
									{ ...scope, pageSize: NEW_ROWS_PAGE_SIZE, types: DEPLOY_EVENT_TYPES, followCursor },
									{ signal: started.signal },
								),
						);
				if (started.signal.aborted) return;
				const events = first ? [] : pages.flatMap((page) => page.events.toReversed());
				if (events.length > 0) handle(events);
				const deploymentsMayHaveChanged = events.length > 0 || missed || pages.some((page) => page.reload);
				if (deploymentsMayHaveChanged) refetch(events);
				cursor = pages.at(-1)!.followCursor;
				missed = false;
			} catch {
				if (first) missed = true;
			} finally {
				if (request === started) request = null;
			}
		};
		const stop = () => {
			request?.abort();
			request = null;
		};
		const onVisibility = () => {
			if (!document.hidden) {
				void check();
				return;
			}
			stop();
			cursor = "";
			missed = true;
		};
		void check();
		const timer = setInterval(() => void check(), NEW_ROWS_CHECK_MS);
		document.addEventListener("visibilitychange", onVisibility);
		return () => {
			clearInterval(timer);
			stop();
			document.removeEventListener("visibilitychange", onVisibility);
		};
	}, [orgId, workspaceId, environmentId, transport, queryClient]);
	return heard;
}
