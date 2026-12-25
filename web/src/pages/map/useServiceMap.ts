import { createQueryOptions, useQuery, useTransport } from "@connectrpc/connect-query";
import {
	listResourceOutputs,
	listWorkspaceResources,
	queryJobActivity,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type JobActivity, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { keepPreviousData, useQueries } from "@tanstack/react-query";

import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { resourcesPollMs, usePollingWorkspaceResources } from "@/hooks/useWorkspaceDeployments";
import { listFailure } from "@/hooks/workspace-resources";
import { configuredJob } from "@/lib/job";
import { msToTimestamp } from "@/lib/time";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { buildGraph } from "./graph";

/** The environment a map shows. */
export type MapScope = Pick<DashboardScope, "orgId" | "workspaceId" | "environmentId" | "envSlug">;

/** References change only when someone edits variables. */
const REFERENCES_POLL_MS = 60_000;
const ACTIVITY_POLL_MS = 15_000;
const DAY_MS = 86_400_000;
const MINUTE_MS = 60_000;
/** The most jobs one activity read names. */
const ACTIVITY_PAGE = 50;

/** The last finished run of each job, read as the Jobs table reads it. */
function useJobRuns(environmentId: string, resources: readonly Resource[]): ReadonlyMap<string, JobActivity> {
	const transport = useTransport();
	const endMs = Math.ceil(useNow(MINUTE_MS).getTime() / MINUTE_MS) * MINUTE_MS;
	const jobs = resources.filter((r) => r.type === ResourceType.JOB && configuredJob(r, environmentId) !== undefined);
	const pages = Array.from({ length: Math.ceil(jobs.length / ACTIVITY_PAGE) }, (_, i) =>
		jobs.slice(i * ACTIVITY_PAGE, (i + 1) * ACTIVITY_PAGE).map((job) => job.id),
	);
	const queries = useQueries({
		queries: pages.map((resourceIds) => ({
			...createQueryOptions(
				queryJobActivity,
				{
					environmentId,
					resourceIds,
					region: "",
					startTime: msToTimestamp(endMs - DAY_MS),
					endTime: msToTimestamp(endMs),
					bucketCount: 1,
				},
				{ transport },
			),
			placeholderData: keepPreviousData,
			refetchInterval: ACTIVITY_POLL_MS,
		})),
	});
	return new Map(queries.flatMap((q) => q.data?.jobs ?? []).map((job) => [job.resourceId, job]));
}

/**
 * The environment's graph. Reading references takes read on the workspace; without it there are no lines.
 * With a `limit`, one page is read, and a workspace holding more resources has a `total` and no graph.
 */
export function useServiceMap({ orgId, workspaceId, environmentId }: MapScope, limit?: number) {
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const readsReferences = grants === "workspace";
	const all = usePollingWorkspaceResources(workspaceId, limit === undefined);
	const first = useQuery(
		listWorkspaceResources,
		{ workspaceId, pageSize: limit ?? 0, includeTotalCount: true },
		{ enabled: limit !== undefined, refetchInterval: (q) => resourcesPollMs(q.state.data?.resources) },
	);
	const listed = limit === undefined ? all : first;
	const total = limit === undefined ? 0 : (first.data?.totalCount ?? 0);
	const tooMany = limit !== undefined && total > limit;
	const small = limit === undefined || (first.data !== undefined && !tooMany);
	const outputs = useQuery(
		listResourceOutputs,
		{ environmentId },
		{ enabled: readsReferences && small, refetchInterval: REFERENCES_POLL_MS },
	);
	const failure = listFailure(listed.error, !readsReferences);
	// A refusal for a caller with no grant in this workspace is an empty list.
	const resources = listed.data?.resources ?? (listed.error !== null && failure === null ? [] : undefined);
	const activities = useJobRuns(environmentId, tooMany ? [] : (resources ?? []));
	const unread = grants === undefined ? undefined : [];
	const references = readsReferences ? outputs.data?.resources : unread;
	const unbuilt = tooMany || resources === undefined || references === undefined;
	const graph = unbuilt ? undefined : buildGraph(resources, references, environmentId, activities);
	return {
		graph,
		total: tooMany ? total : undefined,
		linesHidden: grants !== undefined && !readsReferences,
		error: graph === undefined && !tooMany ? (failure ?? outputs.error) : null,
		refetch: async () => await Promise.all([listed.refetch(), outputs.refetch()]),
	};
}
