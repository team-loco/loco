import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { useMemo, type ReactElement } from "react";
import { useLocation, useNavigate } from "react-router";

import { DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { ErrorState } from "@/components/design/ErrorState";
import { Sparkline } from "@/components/design/Sparkline";
import { resourcePath } from "@/lib/routes";

import { latencyLabel, rateLabel } from "./bucket-row";
import {
	BucketSizeCell,
	NameCell,
	plainCells,
	Regions,
	ResourceCellContext,
	rowPath,
	StatusCell,
	UsageText,
	useCells,
} from "./cells";
import { GroupHeading } from "./GroupHeading";
import { GroupPager } from "./GroupPager";
import { RowActions } from "./RowActions";
import type { ResourceGroup } from "./query";
import {
	buildRows,
	environmentBucketIds,
	GROUP_PAGE_SIZES,
	isDraftRow,
	regionNames,
	rowName,
	serverSorting,
	type DraftRow,
	type ListRow,
} from "./table";
import { useBucketUsage } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";

const DASH = <span className="text-fg4">—</span>;

function RequestsCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const requests = buckets.usage.get(id)?.requests ?? [];
	return (
		<span className="flex items-center gap-3" title="Requests per second over the last hour">
			<span className="min-w-0 flex-1">
				<Sparkline values={buckets.loading ? [] : requests} className="h-6.5 max-w-24 text-fg2" />
			</span>
			<span className="min-w-[62px] shrink-0 text-right font-mono text-[12px] whitespace-nowrap">
				{buckets.loading ? "…" : rateLabel(requests) === "—" ? DASH : rateLabel(requests)}
			</span>
		</span>
	);
}

function LatencyCell({ id }: { id: string }) {
	const { buckets } = useCells();
	return <UsageText text={latencyLabel(buckets.usage.get(id))} className="font-mono text-[12.5px] text-foreground" />;
}

/** A usage cell of a bucket's row; a draft has no usage. */
function UsageOf({ row, children }: { row: ListRow; children: (id: string) => ReactElement }) {
	return isDraftRow(row) ? DASH : children(row.resource.id);
}

function columns(environmentId: string): DataColumn<ListRow>[] {
	return [
		{
			id: "status",
			header: "Status",
			size: 120,
			accessorFn: (row) => (isDraftRow(row) ? undefined : row.cells.get(environmentId)?.status),
			meta: { fit: true, label: "Status" },
			cell: ({ row }) => <StatusCell row={row.original} />,
		},
		{
			id: "name",
			header: "Bucket",
			size: 230,
			accessorFn: rowName,
			meta: { primary: true },
			cell: ({ row }) => <NameCell row={row.original} showType={false} />,
		},
		{
			id: "regions",
			header: "Region",
			size: 110,
			accessorFn: (row) => regionNames(row)[0] ?? "",
			meta: { fit: true },
			cell: ({ row }) => <Regions row={row.original} />,
		},
		{
			id: "requests",
			header: "Requests, last hour",
			size: 220,
			enableSorting: false,
			meta: { grow: true },
			cell: ({ row }) => <UsageOf row={row.original}>{(id) => <RequestsCell id={id} />}</UsageOf>,
		},
		{
			id: "size",
			header: "Size",
			size: 120,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <UsageOf row={row.original}>{(id) => <BucketSizeCell id={id} />}</UsageOf>,
		},
		{
			id: "latency",
			header: "Latency, p95",
			size: 110,
			enableSorting: false,
			meta: { fit: true, defaultHidden: true },
			cell: ({ row }) => <UsageOf row={row.original}>{(id) => <LatencyCell id={id} />}</UsageOf>,
		},
		{
			id: "actions",
			cell: ({ row }) => <RowActions row={row.original} />,
			enableHiding: false,
			meta: { pinEnd: true },
		},
	];
}

/** The buckets matching the view, and its bucket drafts, with their status, region, request rate, size and latency; nothing while there are none. */
export function BucketsGroup({
	view,
	environment,
	group,
	drafts,
}: {
	view: ResourceView;
	environment: Environment;
	group: ResourceGroup;
	drafts: DraftRow[];
}) {
	const { orgId, workspaceId, environments } = view.cells;
	const navigate = useNavigate();
	const { search } = useLocation();
	const { query: listed, resources, total } = group;
	const rows = buildRows(
		resources,
		resources.map(() => []),
		environments,
		environment.id,
	);
	const usage = useBucketUsage(workspaceId, environment.id, environmentBucketIds(rows, environment.id));
	const sorting = [view.state.sort];
	const data: ListRow[] = [...rows, ...(group.pager.page === 0 ? drafts : [])];
	const cols = useMemo(() => columns(environment.id), [environment.id]);
	const table = useDataTable("dashboard-buckets", {
		columns: cols,
		data,
		getRowId: (row) => (isDraftRow(row) ? row.draft.id : row.resource.id),
		...serverSorting(sorting, (sort) => void view.setState({ sort, page: null })),
	});
	if (listed.error !== null)
		return <ErrorState error={listed.error} what="the buckets" rpc={listWorkspaceResources} onRetry={listed.refetch} />;
	const loading = listed.isPending && !view.draftsOnly;
	if (!loading && data.length === 0) return null;
	return (
		<ResourceCellContext value={plainCells(view.cells, usage)}>
			<GroupHeading
				kind="bucket"
				count={loading ? undefined : (total ?? 0) + drafts.length}
				orgId={orgId}
				workspaceId={workspaceId}
			/>
			<DataTable
				table={table}
				label="Buckets"
				loading={loading}
				rowAction="navigate"
				onRowClick={(row) => {
					void navigate(
						isDraftRow(row.original)
							? rowPath(row.original, orgId, workspaceId, search)
							: resourcePath(orgId, workspaceId, row.original.resource.id, { env: environment.slug }),
					);
				}}
			/>
			<GroupPager
				group={group}
				defaultSize={GROUP_PAGE_SIZES.bucket}
				extra={group.pager.page === 0 ? drafts.length : 0}
			/>
		</ResourceCellContext>
	);
}
