import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listVolumes } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { VolumeOrder, type ListedVolume } from "@gen/loco/resource/v1/resource_pb";
import { keepPreviousData } from "@tanstack/react-query";
import type { ColumnSort } from "@tanstack/react-table";
import { ArrowRightIcon, TriangleAlertIcon } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { VOLUME_NEARLY_FULL, VolumeTank } from "@/components/design/VolumeTank";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatBinary } from "@/lib/bucket";
import { resourcePath, resourcesPath } from "@/lib/routes";
import { sizeLabel } from "@/lib/volume";
import { serverSorting } from "@/pages/resources/table";

import type { DashboardScope } from "./widgets";

const VOLUMES_PAGE = 50;
const POLL_MS = 60_000;

const ORDERS: Record<string, VolumeOrder> = {
	name: VolumeOrder.NAME,
	attached: VolumeOrder.ATTACHED_TO,
	used: VolumeOrder.USED,
	size: VolumeOrder.SIZE,
	usage: VolumeOrder.USAGE,
};

const FULLEST_FIRST: ColumnSort = { id: "usage", desc: true };

const DASH = <span className="text-fg4">—</span>;

function Usage({ volume }: { volume: ListedVolume }) {
	const { usage } = volume;
	if (usage === undefined)
		return (
			<span className="flex items-center gap-2 text-[12.5px] whitespace-nowrap text-fg3">
				<VolumeTank className="w-[17px] text-fg3" strokeWidth={1.8} />
				Not measured
			</span>
		);
	const capacity = Number(usage.capacityBytes);
	const share = capacity === 0 ? 0 : Number(usage.usedBytes) / capacity;
	return (
		<span className="flex items-center gap-2 font-mono text-[12.5px]">
			{share >= VOLUME_NEARLY_FULL && (
				<Tooltip>
					<TooltipTrigger render={<span className="flex text-warn" />}>
						<TriangleAlertIcon role="img" aria-label="Nearly full" className="size-3.5" />
					</TooltipTrigger>
					<TooltipContent>Nearly full</TooltipContent>
				</Tooltip>
			)}
			<VolumeTank used={share} className="w-[17px] text-fg2" strokeWidth={1.8} />
			<span className="min-w-[4ch] text-right">{`${Math.min(100, Math.floor(share * 100)).toString()}%`}</span>
		</span>
	);
}

function columns(hrefOf: (resourceId: string) => string): DataColumn<ListedVolume>[] {
	return [
		{
			id: "name",
			enableHiding: false,
			accessorFn: (volume) => volume.name,
			header: "Volume",
			minSize: 100,
			meta: { primary: true, grow: true, fit: true },
			cell: ({ row: { original: volume } }) => (
				<span className="flex min-w-0 items-baseline gap-2">
					<CellText text={volume.name} className="font-mono text-[13px] font-medium text-foreground" />
					{volume.deleteAfter !== undefined && <span className="shrink-0 text-[12px] text-fg3">Deleting</span>}
				</span>
			),
		},
		{
			id: "attached",
			enableHiding: false,
			accessorFn: (volume) => volume.usedBy?.resourceName,
			header: "Attached to",
			minSize: 96,
			meta: { fit: true, hideOnMobile: true },
			cell: ({ row: { original: volume } }) => {
				const user = volume.usedBy;
				if (user === undefined) return <span className="text-[12.5px] text-fg3">Not attached</span>;
				return (
					<CellText
						text={user.detached ? `${user.resourceName}, detached and still running` : user.resourceName}
						render={<Link to={hrefOf(user.resourceId)} />}
						className="text-[13px] text-foreground"
					/>
				);
			},
		},
		{
			id: "used",
			enableHiding: false,
			accessorFn: (volume) => volume.usage?.usedBytes,
			header: "Used",
			sortDescFirst: true,
			minSize: 72,
			meta: { fit: true, align: "end" },
			cell: ({ row: { original: volume } }) =>
				volume.usage === undefined ? (
					DASH
				) : (
					<span className="font-mono text-[12.5px] whitespace-nowrap text-fg2">
						{formatBinary(Number(volume.usage.usedBytes))}
					</span>
				),
		},
		{
			id: "size",
			enableHiding: false,
			accessorFn: (volume) => volume.sizeGib,
			header: "Size",
			sortDescFirst: true,
			minSize: 72,
			meta: { fit: true, align: "end", hideOnMobile: true },
			cell: ({ row: { original: volume } }) => (
				<span className="font-mono text-[12.5px] whitespace-nowrap text-fg2">{sizeLabel(volume.sizeGib)}</span>
			),
		},
		{
			id: "usage",
			enableHiding: false,
			accessorFn: (volume) => volume.usage?.usedBytes,
			header: "Usage",
			sortDescFirst: true,
			minSize: 96,
			meta: { fit: true, align: "end" },
			cell: ({ row: { original: volume } }) => <Usage volume={volume} />,
		},
	];
}

/** Every volume of the environment with how full it is, sorted and paged by the server. */
export function VolumeList({ scope }: { scope: DashboardScope }) {
	const { orgId, workspaceId, environmentId, envSlug, envName } = scope;
	const navigate = useNavigate();
	const [sort, setSort] = useState(FULLEST_FIRST);
	const query = useInfiniteQuery(
		listVolumes,
		{
			environmentId,
			orderBy: ORDERS[sort.id]!,
			descending: sort.desc,
			pageSize: VOLUMES_PAGE,
			pageToken: "",
		},
		{
			placeholderData: keepPreviousData,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
			refetchInterval: POLL_MS,
		},
	);
	// A volume whose measurement changed between two pages can arrive on both.
	const listed = query.data?.pages.flatMap((page) => page.volumes) ?? [];
	const volumes = [...new Map(listed.map((volume) => [volume.resourceId, volume])).values()];
	const hrefOf = (resourceId: string) => resourcePath(orgId, workspaceId, resourceId, { env: envSlug });
	const table = useDataTable("dashboard-volumes", {
		columns: columns(hrefOf),
		data: volumes,
		getRowId: (volume) => volume.resourceId,
		...serverSorting([sort], setSort),
	});
	const error = useHeldRead(query);
	const all = new URLSearchParams({ env: envSlug, type: "volume" }).toString();
	return (
		<Section
			title="Volumes"
			actions={
				<Button
					variant="outline"
					size="sm"
					nativeButton={false}
					render={<Link to={`${resourcesPath(orgId, workspaceId)}?${all}`} />}
				>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			{error !== null && query.data === undefined ? (
				<div className="p-3">
					<PartialError title="Couldn’t load the volumes" error={error} onRetry={query.refetch} />
				</div>
			) : query.data !== undefined && volumes.length === 0 ? (
				<EmptyState
					title={
						<>
							No volumes in <InlineCode>{envName}</InlineCode>
						</>
					}
				/>
			) : (
				<>
					{error !== null && (
						<div className="p-3">
							<PartialError
								title="Couldn’t refresh the volumes"
								detail="Showing what loaded so far."
								error={error}
								onRetry={query.refetch}
							/>
						</div>
					)}
					<DataTable
						table={table}
						label="Volumes"
						loading={query.data === undefined}
						skeletonRows={3}
						rowAction="navigate"
						onRowClick={({ original: volume }) => void navigate(hrefOf(volume.resourceId))}
					/>
					{query.hasNextPage && (
						<div className="flex justify-center border-t border-line2 py-3">
							<Button
								variant="ghost"
								size="sm"
								disabled={query.isFetchingNextPage}
								onClick={() => void query.fetchNextPage()}
							>
								Load more
							</Button>
						</div>
					)}
				</>
			)}
		</Section>
	);
}
