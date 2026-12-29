import { createQueryOptions, useTransport } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { useQueries } from "@tanstack/react-query";
import { retrying, useHeldError } from "@/hooks/useHeldError";

/** The most resources one widget names. */
const NAMED_PAGE = 100;

/** The resources a widget names, as a read of the workspace found them. */
export interface Selection {
	/**
	 * The named resources that exist and the person can read, sorted; empty when none are named. Until
	 * `ready`, the named ones, so a read is never looked up as the one for every resource.
	 */
	ids: string[];
	resources: Resource[];
	/** How many named resources the read did not find. */
	missing: number;
	/** Whether `ids` says what to show. False while loading, on a failed read, and when nothing named is left. */
	ready: boolean;
	/** Resources are named and none of them is left. */
	gone: boolean;
	error: Error | null;
	/** Reads the named resources again, and runs `data` reads only while `ids` says what they should ask for. */
	retry: (...data: (() => Promise<unknown>)[]) => Promise<unknown>;
}

/** Where named resources are looked for; with an environment, only its resources are found. */
export interface SelectionScope {
	workspaceId: string;
	environmentId?: string | undefined;
}

/**
 * Each list of named resources looked up on the server. Equal lists share a read. A request that takes
 * the empty list for every resource is sent only while `ready`.
 */
export function useSelections(
	{ workspaceId, environmentId }: SelectionScope,
	lists: readonly (readonly string[])[],
): Selection[] {
	const transport = useTransport();
	const sorted = lists.map((list) => list.toSorted());
	const unique = [...new Map(sorted.filter((l) => l.length > 0).map((l) => [l.join(), l])).values()];
	const here = environmentId === undefined ? {} : { environmentId, environmentScoped: true };
	const queries = useQueries({
		queries: unique.map((resourceIds) =>
			createQueryOptions(
				listWorkspaceResources,
				{ workspaceId, ...here, resourceIds, pageSize: NAMED_PAGE },
				{ transport },
			),
		),
	});
	// A retry with no data clears each read's error, so one failure stays up while any failed read retries.
	const held = useHeldError(queries.find((q) => q.error !== null)?.error ?? null, queries.some(retrying));
	const reads = new Map(unique.map((list, i) => [list.join(), queries[i]!]));
	const readError = (read: (typeof queries)[number] | undefined) => {
		if (read === undefined) return null;
		return read.error ?? (retrying(read) ? held : null);
	};
	return sorted.map((list) => {
		const read = reads.get(list.join());
		const resources = read?.data?.resources ?? [];
		const found = read?.data !== undefined;
		const gone = found && resources.length === 0;
		const answered = found && !gone;
		const ready = read === undefined || answered;
		return {
			ids: ready ? resources.map((r) => r.id).toSorted() : list,
			resources,
			missing: found ? list.length - resources.length : 0,
			ready,
			gone,
			error: found ? null : readError(read),
			retry: async (...data) =>
				await Promise.all([read?.refetch(), ...(ready ? data.map(async (again) => await again()) : [])]),
		};
	});
}

export function useSelection(scope: SelectionScope, list: readonly string[]): Selection {
	return useSelections(scope, [list])[0]!;
}
