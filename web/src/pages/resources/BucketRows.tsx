import { useMemo, type ReactElement } from "react";

import type { DataColumn } from "@/components/design/DataTable";
import { Sparkline } from "@/components/design/Sparkline";
import { Unavailable } from "@/components/design/Unavailable";

import { latencyLabel, rateLabel } from "./bucket-row";
import {
	BucketSizeCell,
	NameCell,
	plainCells,
	Regions,
	StatusCell,
	UsageText,
	useCells,
	type SharedCellValues,
} from "./cells";
import { withResourceColumns } from "./columns";
import { GroupTable } from "./GroupTable";
import type { ResourceGroup } from "./query";
import {
	buildRows,
	environmentBucketIds,
	isDraftRow,
	regionNames,
	rowName,
	type DraftRow,
	type ListRow,
} from "./table";
import { useBucketUsage } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";

const DASH = <span className="text-fg4">—</span>;

function RequestsCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const requests = buckets.usage.get(id)?.requests ?? [];
	const rateText = () => {
		if (buckets.requestsFailed) return <Unavailable what="requests" />;
		if (buckets.loading) return "…";
		return rateLabel(requests) === "—" ? DASH : rateLabel(requests);
	};
	return (
		<span className="flex items-center gap-3" title="Requests per second over the last hour">
			<span className="min-w-0 flex-1">
				<Sparkline values={buckets.loading ? [] : requests} className="h-6.5 max-w-24 text-fg2" />
			</span>
			<span className="min-w-[62px] shrink-0 text-right font-mono text-[12px] whitespace-nowrap">{rateText()}</span>
		</span>
	);
}

function LatencyCell({ id }: { id: string }) {
	const { buckets } = useCells();
	return (
		<UsageText
			text={latencyLabel(buckets.usage.get(id))}
			className="font-mono text-[12.5px] text-foreground"
			failed={buckets.requestsFailed}
		/>
	);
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
			cell: ({ row }) => <NameCell row={row.original} />,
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
	];
}

/** The buckets matching the view, and its bucket drafts, with their status, region, request rate, size and latency; nothing while there are none. */
export function BucketsGroup({
	view,
	cells,
	group,
	drafts,
}: {
	view: ResourceView;
	cells: SharedCellValues;
	group: ResourceGroup;
	drafts: DraftRow[];
}) {
	const { workspaceId, environments } = cells;
	const environmentId = cells.active?.id ?? "";
	const rows = buildRows(group.resources, [], environments, environmentId);
	const usage = useBucketUsage(workspaceId, environmentId, environmentBucketIds(rows, environmentId));
	const cols = useMemo(() => withResourceColumns(columns(environmentId)), [environmentId]);
	return <GroupTable view={view} group={group} drafts={drafts} columns={cols} cells={plainCells(cells, usage)} />;
}
