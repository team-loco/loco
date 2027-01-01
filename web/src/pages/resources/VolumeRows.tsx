import { useMemo } from "react";

import { CellText, type DataColumn } from "@/components/design/DataTable";
import { configuredVolume, sizeLabel, volumeState } from "@/lib/volume";
import { resourcePath } from "@/lib/routes";
import { Link } from "react-router";

import { Mono, NameCell, plainCells, Regions, StatusCell, useCells, type SharedCellValues } from "./cells";
import { withResourceColumns } from "./columns";
import { GroupTable } from "./GroupTable";
import type { ResourceGroup } from "./query";
import { isDraftRow, regionNames, rowName, type DraftRow, type ListRow } from "./table";
import { NO_BUCKET_USAGE } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";

const DASH = <span className="text-fg4">—</span>;

function VolumeSizeCell({ row }: { row: ListRow }) {
	const { active } = useCells();
	if (isDraftRow(row)) return DASH;
	const size = configuredVolume(row.resource, active?.id ?? "")?.sizeGib;
	return <Mono text={size === undefined ? null : sizeLabel(size)} />;
}

/** The service or job a volume is attached to; a dash when the API has not said. */
function UsedByCell({ row }: { row: ListRow }) {
	const { orgId, workspaceId, active } = useCells();
	if (isDraftRow(row)) return DASH;
	const state = volumeState(row.resource, active?.id ?? "");
	if (state === undefined) return DASH;
	const user = state.usedBy;
	if (user === undefined) return <span className="text-[12.5px] text-fg3">Not attached</span>;
	return (
		<CellText
			text={user.resourceName}
			render={
				<Link
					to={resourcePath(orgId, workspaceId, user.resourceId, {
						env: active?.slug ?? null,
					})}
				/>
			}
			className="text-[13px] text-foreground"
		/>
	);
}

function columns(environmentId: string): DataColumn<ListRow>[] {
	return [
		{
			id: "status",
			header: "Status",
			size: 130,
			accessorFn: (row) => (isDraftRow(row) ? undefined : row.cells.get(environmentId)?.status),
			meta: { fit: true, label: "Status" },
			cell: ({ row }) => <StatusCell row={row.original} />,
		},
		{
			id: "name",
			header: "Volume",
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
			id: "size",
			header: "Size",
			size: 120,
			enableSorting: false,
			meta: { fit: true },
			cell: ({ row }) => <VolumeSizeCell row={row.original} />,
		},
		{
			id: "used-by",
			header: "Used by",
			size: 200,
			enableSorting: false,
			meta: { grow: true },
			cell: ({ row }) => <UsedByCell row={row.original} />,
		},
	];
}

/** The volumes matching the view, and its volume drafts, with their status, region, size and user; nothing while there are none. */
export function VolumesGroup({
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
	const environmentId = cells.active?.id ?? "";
	const cols = useMemo(() => withResourceColumns(columns(environmentId)), [environmentId]);
	return (
		<GroupTable view={view} group={group} drafts={drafts} columns={cols} cells={plainCells(cells, NO_BUCKET_USAGE)} />
	);
}
