import type { ColumnSort } from "@tanstack/react-table";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { Link, useNavigate } from "react-router";

import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { Skeleton } from "@/components/design/Skeleton";
import { Sparkline } from "@/components/design/Sparkline";
import { ResourceStatusBadge } from "@/components/design/StatusBadge";
import { resourcePath } from "@/lib/routes";

import { latencyLabel, objectsLabel, rateLabel, sizeLabel } from "./bucket-row";
import { Regions, useCells } from "./cells";
import { GroupHeading } from "./GroupHeading";
import { RowActions } from "./RowActions";
import { ENV_PREFIX, regionNames, serverSorting, type ResourceRow } from "./table";

const DASH = <span className="text-fg4">—</span>;

function UsageText({ text, className }: { text: string; className: string }) {
	const { buckets } = useCells();
	if (buckets.loading) return <Skeleton className="h-3 w-14" />;
	return text === "—" ? DASH : <CellText text={text} className={className} />;
}

function RequestsCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const requests = buckets.usage.get(id)?.requests ?? [];
	return (
		<span className="flex items-center gap-3" title="Requests per second over the last hour">
			<span className="min-w-0 flex-1">
				<Sparkline values={buckets.loading ? [] : requests} className="h-6.5 max-w-24 text-fg2" />
			</span>
			<span className="min-w-[62px] shrink-0 text-right font-mono text-[12px] whitespace-nowrap">
				{buckets.loading ? "…" : rateLabel(requests)}
			</span>
		</span>
	);
}

function SizeCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const usage = buckets.usage.get(id);
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<UsageText text={sizeLabel(usage)} className="font-mono text-[12.5px] text-foreground" />
			<CellText text={objectsLabel(usage)} className="text-[12px] text-fg3" />
		</div>
	);
}

function NameCell({ resource }: { resource: Resource }) {
	const { orgId, workspaceId } = useCells();
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<CellText
				text={resource.name}
				render={<Link to={resourcePath(orgId, workspaceId, resource.id)} />}
				className="text-[14.5px] font-medium text-foreground"
			/>
			<CellText text={resource.description ?? ""} className="text-[12.5px] text-fg3" />
		</div>
	);
}

function LatencyCell({ id }: { id: string }) {
	const { buckets } = useCells();
	return <UsageText text={latencyLabel(buckets.usage.get(id))} className="font-mono text-[12.5px] text-foreground" />;
}

function columns(environment: Environment): DataColumn<ResourceRow>[] {
	return [
		{
			id: `${ENV_PREFIX}${environment.slug}`,
			header: "Status",
			size: 120,
			accessorFn: (row) => row.cells.get(environment.id)?.status,
			meta: { fit: true, label: "Status" },
			cell: ({ row }) => <ResourceStatusBadge status={row.original.cells.get(environment.id)?.status} />,
		},
		{
			id: "name",
			header: "Bucket",
			size: 230,
			accessorFn: (row) => row.resource.name,
			meta: { primary: true },
			cell: ({ row }) => <NameCell resource={row.original.resource} />,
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
			cell: ({ row }) => <RequestsCell id={row.original.resource.id} />,
		},
		{
			id: "size",
			header: "Size",
			size: 120,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <SizeCell id={row.original.resource.id} />,
		},
		{
			id: "latency",
			header: "Latency, p95",
			size: 110,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <LatencyCell id={row.original.resource.id} />,
		},
		{
			id: "actions",
			cell: ({ row }) => <RowActions row={row.original} />,
			enableHiding: false,
			meta: { pinEnd: true },
		},
	];
}

/** The buckets of a page of resources with their status, region, request rate, size and latency. */
export function BucketsGroup({
	rows,
	count,
	environment,
	sorting,
	onSort,
}: {
	rows: ResourceRow[];
	count: number | undefined;
	environment: Environment;
	sorting: ColumnSort[];
	onSort: (sort: ColumnSort) => void;
}) {
	const { orgId, workspaceId } = useCells();
	const navigate = useNavigate();
	const table = useDataTable("dashboard-buckets", {
		columns: columns(environment),
		data: rows,
		getRowId: (row) => row.resource.id,
		...serverSorting(sorting, onSort),
	});
	return (
		<>
			<GroupHeading kind="bucket" count={count} />
			<DataTable
				table={table}
				label="Buckets"
				rowAction="navigate"
				onRowClick={(row) => {
					void navigate(resourcePath(orgId, workspaceId, row.original.resource.id, { env: environment.slug }));
				}}
			/>
		</>
	);
}
