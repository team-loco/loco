import { functionalUpdate } from "@tanstack/react-table";
import { useQueryStates } from "nuqs";
import { useMemo, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";

import { columnVisibilityParser } from "@/components/design/column-visibility";
import { DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { PartialError } from "@/components/design/ErrorState";
import { useCurrentDeployments } from "@/hooks/useWorkspaceDeployments";

import { ResourceCellContext, rowPath, type ResourceCellValues } from "./cells";
import { GroupHeading } from "./GroupHeading";
import { GroupPager } from "./GroupPager";
import type { ResourceGroup } from "./query";
import {
	buildRows,
	GROUP_PARAMS,
	isDraftRow,
	placeholderRows,
	serverSorting,
	type DraftRow,
	type ListRow,
} from "./table";
import type { ResourceView } from "./useResourceView";

const LABELS = { service: "Services", job: "Jobs", bucket: "Buckets", volume: "Volumes" } as const;
const TABLE_IDS = {
	service: "resources",
	job: "resources-jobs",
	bucket: "resources-buckets",
	volume: "resources-volumes",
} as const;

/**
 * One type's heading, table and pager, its drafts after the first page's rows, the shown columns held in the URL;
 * nothing while it has no rows.
 */
export function GroupTable({
	view,
	group,
	drafts,
	columns,
	cells,
	notice,
}: {
	view: ResourceView;
	group: ResourceGroup;
	drafts: DraftRow[];
	columns: DataColumn<ListRow>[];
	cells: ResourceCellValues;
	/** Shown between the heading and the table. */
	notice?: ReactNode;
}) {
	const { kind, resources, total } = group;
	const { orgId, workspaceId, environments, active } = view.cells;
	const navigate = useNavigate();
	const { search } = useLocation();
	const parsers = useMemo(() => ({ cols: columnVisibilityParser(columns) }), [columns]);
	const [{ cols }, setCols] = useQueryStates(parsers, {
		history: "replace",
		urlKeys: { cols: GROUP_PARAMS[kind].cols },
	});
	const { deployments, loading: deploymentsPending } = useCurrentDeployments(
		kind === "bucket" || kind === "volume" ? [] : resources,
	);
	const rows = buildRows(resources, deployments, environments, active?.id, deploymentsPending);
	const shownDrafts = group.pager.page === 0 ? drafts : [];
	const data: ListRow[] = [...rows, ...shownDrafts];
	const sorting = [view.state.sort];
	const table = useDataTable(TABLE_IDS[kind], {
		columns,
		data,
		getRowId: (row) => (isDraftRow(row) ? row.draft.id : row.resource.id),
		...serverSorting(sorting, view.setSort),
		state: { sorting, columnVisibility: cols },
		onColumnVisibilityChange: (updater) => {
			void setCols({ cols: functionalUpdate(updater, cols) });
		},
	});
	if (group.error !== null)
		return (
			<PartialError
				title={`Couldn’t load the ${LABELS[kind].toLowerCase()}`}
				error={group.error}
				onRetry={group.query.refetch}
			/>
		);
	const { loading } = group;
	const hidden = kind === "volume" && view.filter.type !== "volume" ? (view.facets?.attachedVolumes ?? 0) : 0;
	const placeholders = placeholderRows(view.facets, kind, group.size, hidden);
	const claimsNoRows = loading ? placeholders === 0 : resources.length + drafts.length === 0;
	if (claimsNoRows) return null;
	return (
		<ResourceCellContext value={cells}>
			<GroupHeading kind={kind} count={loading ? undefined : (total ?? 0) + drafts.length} view={view} />
			{notice}
			<DataTable
				table={table}
				label={LABELS[kind]}
				loading={loading}
				skeletonRows={placeholders}
				rowAction="navigate"
				onRowClick={(row) => void navigate(rowPath(row.original, orgId, workspaceId, search, active?.slug))}
				className="[--row-h:62px]"
			/>
			<GroupPager group={group} extra={shownDrafts.length} />
		</ResourceCellContext>
	);
}
