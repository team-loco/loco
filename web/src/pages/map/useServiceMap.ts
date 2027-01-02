import { createClient } from "@connectrpc/connect";
import { useQuery, useTransport } from "@connectrpc/connect-query";
import {
	listResourceOutputs,
	listWorkspaceResources,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceService, ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { useQueries } from "@tanstack/react-query";

import { useHeldError, useHeldRead } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { resourcesPollMs, usePollingWorkspaceResources } from "@/hooks/useWorkspaceDeployments";
import { listFailure } from "@/hooks/workspace-resources";
import { configuredJob } from "@/lib/job";
import { msToTimestamp } from "@/lib/time";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { buildGraph, spareVolumes } from "./graph";

/** The environment a map shows. */
export type MapScope = Pick<DashboardScope, "orgId" | "workspaceId" | "environmentId" | "envSlug">;

/** References change only when someone edits variables. */
const REFERENCES_POLL_MS = 60_000;
const ACTIVITY_POLL_MS = 15_000;
const DAY_MS = 86_400_000;
/** The most resources a map's settings hide. */
const HIDDEN_MAX = 100;
/** The most jobs one activity read names. */
const ACTIVITY_PAGE = 50;

/**
 * The last finished run of each job, read as the Jobs table reads it: it counts runs in regions the job has
 * left, which the resource list leaves out. The window is set when a read is sent, so the last answer stays
 * on screen while the next one loads.
 */
function useJobRuns(environmentId: string, resources: readonly Resource[]) {
	const client = createClient(ResourceService, useTransport());
	const jobs = resources.filter((r) => r.type === ResourceType.JOB && configuredJob(r, environmentId) !== undefined);
	const pages = Array.from({ length: Math.ceil(jobs.length / ACTIVITY_PAGE) }, (_, i) =>
		jobs.slice(i * ACTIVITY_PAGE, (i + 1) * ACTIVITY_PAGE).map((job) => job.id),
	);
	const queries = useQueries({
		queries: pages.map((resourceIds) => ({
			queryKey: ["service-map-job-runs", environmentId, resourceIds],
			queryFn: async ({ signal }: { signal: AbortSignal }) => {
				const endMs = Date.now();
				const request = {
					environmentId,
					resourceIds,
					startTime: msToTimestamp(endMs - DAY_MS),
					endTime: msToTimestamp(endMs),
					bucketCount: 1,
				};
				return await client.queryJobActivity(request, { signal });
			},
			refetchInterval: ACTIVITY_POLL_MS,
		})),
	});
	const error = useHeldError(
		queries.find((q) => q.error !== null)?.error ?? null,
		queries.some((q) => q.isFetching),
	);
	return {
		runs: new Map(queries.flatMap((q) => q.data?.jobs ?? []).map((job) => [job.resourceId, job])),
		error,
		refetch: async () => await Promise.all(queries.map(async (q) => await q.refetch())),
	};
}

/**
 * The environment's graph. Reading references takes read on the workspace; without it there are no lines.
 * With a `limit`, one page is read, and more resources than that to draw give a `total` and no graph.
 * `hidden` resources are left off.
 */
export function useServiceMap(
	{ orgId, workspaceId, environmentId }: MapScope,
	limit?: number,
	hidden: readonly string[] = [],
) {
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const readsReferences = grants === "workspace";
	// A page holds every resource that could be drawn once the hidden ones are left off.
	const pageSize = (limit ?? 0) + (hidden.length > 0 ? HIDDEN_MAX : 0);
	const first = useQuery(
		listWorkspaceResources,
		{ workspaceId, pageSize, includeTotalCount: true, includeFacets: true },
		{ enabled: limit !== undefined, refetchInterval: (q) => resourcesPollMs(q.state.data?.resources) },
	);
	// Volumes are not boxes, so they count against neither the limit nor what a page must hold.
	const volumeCount = first.data?.facets?.types.find((one) => one.type === ResourceType.VOLUME)?.count ?? 0;
	const listedCount = first.data?.totalCount ?? 0;
	const read = limit === undefined ? 0 : listedCount - volumeCount;
	const crowded = limit !== undefined && listedCount > pageSize && read <= pageSize;
	const all = usePollingWorkspaceResources(workspaceId, limit === undefined || crowded);
	const listed = limit === undefined || crowded ? all : first;
	const shown =
		listed.data?.resources.filter((r) => r.type !== ResourceType.VOLUME && !hidden.includes(r.id)).length ?? 0;
	// Past one page the hidden ones cannot be counted out, so the whole count stands.
	const total = read > pageSize ? read : shown;
	const tooMany = limit !== undefined && total > limit;
	const small = limit === undefined || (listed.data !== undefined && !tooMany);
	const outputs = useQuery(
		listResourceOutputs,
		{ environmentId, referencesOnly: true },
		{ enabled: readsReferences && small, refetchInterval: REFERENCES_POLL_MS },
	);
	// A retry with no data clears the query's error.
	const listedError = useHeldRead(listed);
	const failure = listFailure(listedError, !readsReferences);
	// A refusal for a caller with no grant in this workspace is an empty list.
	const drawn = listed.data?.resources.filter((r) => !hidden.includes(r.id));
	const resources = drawn ?? (listedError !== null && failure === null ? [] : undefined);
	const jobRuns = useJobRuns(environmentId, tooMany ? [] : (resources ?? []));
	const unread = grants === undefined ? undefined : [];
	// A retry with no data clears the query's error.
	const outputsError = useHeldRead(outputs);
	// A failed read of the references leaves the boxes, without lines.
	const failed = outputs.data === undefined && outputs.errorUpdateCount > 0;
	const references = readsReferences ? (outputs.data?.resources ?? (failed ? [] : undefined)) : unread;
	const unbuilt = tooMany || resources === undefined || references === undefined;
	const graph = unbuilt ? undefined : buildGraph(resources, references, environmentId, jobRuns.runs);
	const linesHidden = grants !== undefined && !readsReferences;
	return {
		graph,
		/** The environment's volumes, docked or not, and those of them on the shelf. */
		volumes: unbuilt ? [] : resources.filter((r) => r.type === ResourceType.VOLUME),
		spare: unbuilt ? [] : spareVolumes(resources, environmentId),
		total: tooMany ? total : undefined,
		linesHidden,
		linesUnknown: linesHidden || failed,
		error: graph === undefined && !tooMany ? failure : null,
		referencesError: failed ? outputsError : null,
		jobRunsError: jobRuns.error,
		refetch: async () => await Promise.all([listed.refetch(), outputs.refetch(), jobRuns.refetch()]),
	};
}
