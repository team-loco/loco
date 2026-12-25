import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { functionalUpdate } from "@tanstack/react-table";
import { useQueryStates } from "nuqs";
import { useMemo, type ReactNode } from "react";
import { useLocation, useNavigate } from "react-router";

import { columnVisibilityParser } from "@/components/design/column-visibility";
import { DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { ErrorState } from "@/components/design/ErrorState";
import { useCurrentDeployments } from "@/hooks/useWorkspaceDeployments";

import { ResourceCellContext, rowPath, type ResourceCellValues } from "./cells";
import { GroupHeading } from "./GroupHeading";
import { GroupPager } from "./GroupPager";
import type { ResourceGroup } from "./query";
import {
	buildRows,
	GROUP_PAGE_SIZES,
	GROUP_PARAMS,
	isDraftRow,
	serverSorting,
	type DraftRow,
	type ListRow,
} from "./table";
import type { ResourceView } from "./useResourceView";

const LABELS = { service: "Services", job: "Jobs", bucket: "Buckets" } as const;
const TABLE_IDS = { service: "resources", job: "resources-jobs", bucket: "resources-buckets" } as const;
// The columns whose values come from a resource's deployments.
const DEPLOYMENT_COLUMNS = ["version", "replicas", "deploy", "image"];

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
	const needsDeployments = DEPLOYMENT_COLUMNS.some((id) => cols[id] === true);
	const deployments = useCurrentDeployments(needsDeployments ? resources : []);
	const rows = buildRows(resources, deployments, environments, active?.id);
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
			<ErrorState
				error={group.error}
				what={`the ${LABELS[kind].toLowerCase()}`}
				rpc={listWorkspaceResources}
				onRetry={group.query.refetch}
			/>
		);
	const loading = group.loading && !view.draftsOnly;
	if (!loading && resources.length + drafts.length === 0) return null;
	return (
		<ResourceCellContext value={cells}>
			<GroupHeading kind={kind} count={loading ? undefined : (total ?? 0) + drafts.length} view={view} />
			{notice}
			<DataTable
				table={table}
				label={LABELS[kind]}
				loading={loading}
				rowAction="navigate"
				onRowClick={(row) => void navigate(rowPath(row.original, orgId, workspaceId, search))}
				className="[--row-h:62px]"
			/>
			<GroupPager group={group} defaultSize={GROUP_PAGE_SIZES[kind]} extra={shownDrafts.length} />
		</ResourceCellContext>
	);
}
