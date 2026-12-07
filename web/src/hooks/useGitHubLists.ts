import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listBranches, listRepositories } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { useEffect } from "react";

// A list longer than this many pages is cut off; the search box narrows what was loaded.
const MAX_PAGES = 30;

function useRestOfPages(pages: {
	hasNextPage: boolean;
	isFetchingNextPage: boolean;
	isError: boolean;
	data: { pages: unknown[] } | undefined;
	fetchNextPage: () => unknown;
}) {
	const loaded = pages.data?.pages.length ?? 0;
	const more = pages.hasNextPage && !pages.isFetchingNextPage && !pages.isError && loaded < MAX_PAGES;
	// The list is paged by the server; the rest of it is requested one page after another.
	useEffect(() => {
		if (more) void pages.fetchNextPage();
	}, [more, pages]);
}

/** Every repository an installation can read, loaded page by page. */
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
	useRestOfPages(pages);
	return {
		repositories: pages.data?.pages.flatMap((page) => page.repositories) ?? [],
		loading: pages.isPending && pages.fetchStatus !== "idle",
		loadingMore: pages.hasNextPage,
		error: pages.error,
	};
}

/** Every branch of a repository, loaded page by page. */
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
	useRestOfPages(pages);
	return {
		branches: pages.data?.pages.flatMap((page) => page.branches) ?? [],
		loading: pages.isPending && pages.fetchStatus !== "idle",
		loadingMore: pages.hasNextPage,
		error: pages.error,
	};
}
