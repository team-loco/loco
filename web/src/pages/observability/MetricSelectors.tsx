import { useDeferredValue, useState } from "react";
import { useInfiniteQuery } from "@connectrpc/connect-query";
import { BoxIcon, CheckIcon } from "lucide-react";
import { ResourceOrder, type Resource } from "@gen/loco/resource/v1/resource_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { PartialError } from "@/components/design/ErrorState";
import { CommandGroup, CommandItem } from "@/components/design/Command";
import { FilterPopover } from "@/components/design/FilterPopover";
import { useHeldRead } from "@/hooks/useHeldError";

const RESOURCE_PAGE_SIZE = 20;

export function MetricResources({
	workspaceId,
	environmentId,
	selected,
	ready,
	pending,
	custom,
	onChange,
}: {
	workspaceId: string;
	environmentId: string;
	selected: Resource[];
	ready: boolean;
	pending: boolean;
	/** The page's query is one this list can't show; choosing replaces it. */
	custom: boolean;
	onChange: (resources: Resource[]) => void;
}) {
	const [search, setSearch] = useState("");
	const query = useDeferredValue(search);
	const scopeReady = workspaceId !== "" && environmentId !== "";
	const pages = useInfiniteQuery(
		listWorkspaceResources,
		{ workspaceId, environmentId, query, pageSize: RESOURCE_PAGE_SIZE, orderBy: ResourceOrder.NAME, pageToken: "" },
		{
			enabled: ready && scopeReady,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	const failure = useHeldRead(pages);
	const listed = pages.data?.pages.flatMap((page) => page.resources) ?? [];
	const pinned = selected.filter((resource) => !listed.some((item) => item.id === resource.id));
	let value = pending ? "Loading resources…" : "All resources";
	if (selected.length === 1) value = selected[0]?.name ?? value;
	if (selected.length > 1) value = `${selected.length.toString()} resources`;
	if (custom) value = "";
	const toggle = (resource: Resource) => {
		const exists = selected.some((item) => item.id === resource.id);
		onChange(exists ? selected.filter((item) => item.id !== resource.id) : [...selected, resource]);
	};
	const option = (resource: Resource) => (
		<CommandItem
			key={resource.id}
			value={resource.id}
			onSelect={() => {
				toggle(resource);
			}}
		>
			<BoxIcon className="text-fg3" />
			<span className="min-w-0 truncate">{resource.name}</span>
			{selected.some((item) => item.id === resource.id) && <CheckIcon />}
		</CommandItem>
	);
	return (
		<FilterPopover
			icon={<BoxIcon />}
			label="Resources"
			value={value}
			placeholder="Search resources…"
			onSearch={setSearch}
			width="w-max min-w-(--anchor-width) max-w-[min(20rem,calc(100vw-32px))]"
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
								onChange([]);
								close();
							}}
						>
							<span>All resources</span>
							{selected.length === 0 && !custom && <CheckIcon />}
						</CommandItem>
					)}
					{pinned.length > 0 && <CommandGroup heading="Selected">{pinned.map(option)}</CommandGroup>}
					<CommandGroup>{listed.map(option)}</CommandGroup>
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
