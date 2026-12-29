import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listBranches, listRepositories } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { useEffect } from "react";
import { retrying, useHeldError } from "@/hooks/useHeldError";

// A list longer than this many pages is cut off; the search box narrows what was loaded.
const MAX_PAGES = 30;

/** Every item of a list the server pages, requested one page after another. */
function useAllPages<P, T>(
	pages: {
		hasNextPage: boolean;
		isFetchingNextPage: boolean;
		isLoading: boolean;
		error: Error | null;
		isFetching: boolean;
		errorUpdatedAt: number;
		dataUpdatedAt: number;
		data: { pages: P[] } | undefined;
		fetchNextPage: () => unknown;
		refetch: () => Promise<unknown>;
	},
	items: (page: P) => T[],
) {
	const error = useHeldError(pages.error, retrying(pages));
	const loaded = pages.data?.pages.length ?? 0;
	const hasRoom = loaded < MAX_PAGES;
	const wantsMore = pages.hasNextPage && hasRoom;
	const idle = !pages.isFetchingNextPage && pages.error === null;
	const more = wantsMore && idle;
	useEffect(() => {
		if (more) void pages.fetchNextPage();
	}, [more, pages]);
	return {
		items: pages.data?.pages.flatMap(items) ?? [],
		loading: pages.isLoading,
		/** Pages are still being requested. */
		loadingMore: wantsMore,
		/** The list is longer than the pages loaded; the rest cannot be searched. */
		truncated: pages.hasNextPage && !hasRoom,
		error,
		refetch: pages.refetch,
	};
}

/** Every repository an installation can read. */
export function useRepositories(workspaceId: string, installationId: string) {
	const pages = useInfiniteQuery(
		listRepositories,
		{ workspaceId, installationId: installationId === "" ? 0n : BigInt(installationId), pageToken: "" },
		{
			enabled: workspaceId !== "" && installationId !== "",
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	return useAllPages(pages, (page) => page.repositories);
}

/** Every branch of a repository. */
export function useBranches(workspaceId: string, repository: string) {
	const pages = useInfiniteQuery(
		listBranches,
		{ workspaceId, repository, pageToken: "" },
		{
			enabled: workspaceId !== "" && repository !== "",
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	return useAllPages(pages, (page) => page.branches);
}
