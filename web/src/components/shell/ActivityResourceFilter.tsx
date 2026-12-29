import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceOrder, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { BoxIcon, CheckIcon } from "lucide-react";
import { useDeferredValue, useState } from "react";

import { PartialError } from "@/components/design/ErrorState";
import { CommandGroup, CommandItem } from "@/components/design/Command";
import { FilterPopover } from "@/components/design/FilterPopover";
import { retrying, useHeldError } from "@/hooks/useHeldError";

const RESOURCE_PAGE_SIZE = 20;

/** The activity drawer's resource choice: the workspace's resources, searched and paged on the server. */
export function ActivityResourceFilter({
	workspaceId,
	slug,
	selected,
	onChange,
}: {
	workspaceId: string;
	/** The chosen resource, or "" for all of them; `selected` is its record once loaded. */
	slug: string;
	selected: Resource | undefined;
	onChange: (slug: string) => void;
}) {
	const [search, setSearch] = useState("");
	const query = useDeferredValue(search);
	const pages = useInfiniteQuery(
		listWorkspaceResources,
		{ workspaceId, query, pageSize: RESOURCE_PAGE_SIZE, orderBy: ResourceOrder.NAME, pageToken: "" },
		{ pageParamKey: "pageToken", getNextPageParam: (last) => last.nextPageToken || undefined },
	);
	const failure = useHeldError(pages.error, retrying(pages));
	const listed = pages.data?.pages.flatMap((page) => page.resources) ?? [];
	const pinned =
		selected !== undefined && matchesSearch(selected, query) && !listed.some((r) => r.id === selected.id)
			? [selected]
			: [];
	const option = (resource: Resource, close: () => void) => (
		<CommandItem
			key={resource.id}
			value={resource.id}
			onSelect={() => {
				onChange(resource.slug);
				close();
			}}
		>
			<span className="min-w-0 flex-1 truncate">{resource.name}</span>
			{resource.id === selected?.id && <CheckIcon className="size-3.5" />}
		</CommandItem>
	);
	return (
		<FilterPopover
			icon={<BoxIcon />}
			label="Resource"
			value={selected?.name ?? slug}
			placeholder="Search resources…"
			onSearch={setSearch}
			onClear={
				slug === ""
					? undefined
					: () => {
							onChange("");
						}
			}
			footer={
				failure === null ? undefined : (
					<PartialError title="Couldn’t search resources" error={failure} onRetry={pages.refetch} />
				)
			}
		>
			{(close) => (
				<>
					{query === "" && (
						<CommandItem
							value="all"
							onSelect={() => {
								onChange("");
								close();
							}}
						>
							<span className="flex-1">All resources</span>
							{slug === "" && <CheckIcon className="size-3.5" />}
						</CommandItem>
					)}
					{pinned.map((r) => option(r, close))}
					<CommandGroup>{listed.map((r) => option(r, close))}</CommandGroup>
					{pages.isPending && failure === null && (
						<div role="status" className="px-3 py-2 text-[12px] text-fg3">
							Loading resources…
						</div>
					)}
					{pages.hasNextPage && (
						<CommandItem value="more" disabled={pages.isFetchingNextPage} onSelect={() => void pages.fetchNextPage()}>
							Show more
						</CommandItem>
					)}
				</>
			)}
		</FilterPopover>
	);
}

function matchesSearch(resource: Resource, text: string) {
	const needle = text.trim().toLowerCase();
	return needle === "" || [resource.name, resource.slug].some((value) => value.toLowerCase().includes(needle));
}
