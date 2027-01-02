import { useMemo } from "react";

import { Scope } from "@gen/loco/token/v1/token_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { CellText, type DataColumn } from "@/components/design/DataTable";
import { RetentionRing } from "@/components/design/RetentionRing";
import { VolumeTank } from "@/components/design/VolumeTank";
import { NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { configuredVolume, sizeLabel, volumeState } from "@/lib/volume";
import { resourcePath } from "@/lib/routes";
import { maybeTsMs } from "@/lib/time";
import { useRetentionLeft } from "@/lib/volume-retention";
import { useVolumeDeletion } from "@/pages/volume/useVolumeDeletion";
import { Link } from "react-router";

import { Mono, NameCell, plainCells, useCells, type SharedCellValues } from "./cells";
import { storageColumns, withResourceColumns } from "./columns";
import { GroupTable } from "./GroupTable";
import type { ResourceGroup } from "./query";
import { isDraftRow, type ListRow } from "./table";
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
	const deleteAfterMs = useDeleteAfterMs(row);
	if (isDraftRow(row)) return DASH;
	if (deleteAfterMs !== undefined) return <RestoreButton resource={row.resource} />;
	const state = volumeState(row.resource, active?.id ?? "");
	if (state === undefined) return DASH;
	const user = state.usedBy;
	if (user === undefined) return <span className="text-[12.5px] text-fg3">Not attached</span>;
	return (
		<CellText
			text={user.detached ? `${user.resourceName}, detached and still running` : user.resourceName}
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

/** When Loco removes a deleted volume's files; undefined for one that is not being deleted. */
function useDeleteAfterMs(row: ListRow): number | undefined {
	const { active } = useCells();
	if (isDraftRow(row)) return undefined;
	return maybeTsMs(volumeState(row.resource, active?.id ?? "")?.deleteAfter);
}

/** A volume's name, after a closing ring while it is being deleted, with the time left under it. */
function VolumeNameCell({ row }: { row: ListRow }) {
	const deleteAfterMs = useDeleteAfterMs(row);
	if (deleteAfterMs === undefined) return <NameCell row={row} />;
	return <DeletingNameCell row={row} deleteAfterMs={deleteAfterMs} />;
}

function DeletingNameCell({ row, deleteAfterMs }: { row: ListRow; deleteAfterMs: number }) {
	const { nowMs } = useCells();
	const left = useRetentionLeft(deleteAfterMs, nowMs);
	return (
		<NameCell
			row={row}
			lead={
				<RetentionRing remaining={left?.remaining} strokeWidth={7} className="size-6">
					<VolumeTank deleting strokeWidth={2.4} className="w-2.5 text-fg3" />
				</RetentionRing>
			}
			sub={<span className="text-[12.5px] text-fg3">{left?.text}</span>}
		/>
	);
}

/** Restores a deleted volume from its row. */
function RestoreButton({ resource }: { resource: Resource }) {
	const { orgId, workspaceId, active } = useCells();
	const canWrite = useMyScopes().holds(orgId, workspaceId, Scope.WRITE, resource.id);
	const deletion = useVolumeDeletion(resource, active);
	return (
		<Button
			variant="outline"
			size="sm"
			disabled={!canWrite || deletion.restorePending}
			title={canWrite ? undefined : NEEDS_WRITE}
			onClick={(event) => {
				event.stopPropagation();
				void deletion.confirmRestore();
			}}
		>
			Restore
		</Button>
	);
}

function columns(environmentId: string): DataColumn<ListRow>[] {
	const shared = storageColumns(environmentId, "Volume").map((column) =>
		column.id === "name"
			? { ...column, cell: ({ row }: { row: { original: ListRow } }) => <VolumeNameCell row={row.original} /> }
			: column,
	);
	return [
		...shared,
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

/** The volumes matching the view, with their status, region, size and user; nothing while there are none. */
export function VolumesGroup({
	view,
	cells,
	group,
}: {
	view: ResourceView;
	cells: SharedCellValues;
	group: ResourceGroup;
}) {
	const environmentId = cells.active?.id ?? "";
	const cols = useMemo(() => withResourceColumns(columns(environmentId)), [environmentId]);
	return <GroupTable view={view} group={group} drafts={[]} columns={cols} cells={plainCells(cells, NO_BUCKET_USAGE)} />;
}
