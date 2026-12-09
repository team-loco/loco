import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { ErrorState } from "@/components/design/ErrorState";
import { Pager } from "@/components/design/Pager";
import { useShownPage } from "@/hooks/useTokenPage";
import { tokenPageLabel } from "@/lib/paging";

import { ResourceList } from "./ResourceList";
import { ResourcesCard } from "./ResourcesCard";
import { shownDrafts, useResourceList } from "./query";
import { PAGE_SIZES, typeInput, typeOptions } from "./table";
import { useResourceView } from "./useResourceView";

/** The workspace's resources in one table with their search, filters, sorting, paging and row menus. */
export function ResourcesTable({ orgId, workspaceId }: { orgId: string; workspaceId: string }) {
	const view = useResourceView(orgId, workspaceId);
	const { state, setState, filter, draftsOnly } = view;
	const { listed, pager } = useResourceList(
		view.listInput(typeInput(filter.type), state.size),
		state.page,
		(page) => void setState({ page }),
		draftsOnly,
	);
	const resources = draftsOnly ? [] : (listed.query.data?.resources ?? []);
	const drafts = state.page.length === 0 ? shownDrafts(view.drafts, filter) : [];
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, state.size, draftsOnly ? drafts.length : resources.length, view.matched),
		listed.query.isPlaceholderData && !draftsOnly,
	);
	return (
		<ResourcesCard view={view} types={typeOptions(view.facets)}>
			{listed.error === null ? (
				<>
					<ResourceList
						view={view}
						resources={resources}
						drafts={drafts}
						ready={listed.query.isSuccess}
						loading={listed.query.isPending || listed.resetting}
						label="Resources"
						nameHeader="Resource"
					/>
					<Pager
						{...pager}
						{...shown}
						total={resources.length + drafts.length}
						pageSizes={PAGE_SIZES}
						pageSize={state.size}
						onPageSize={(size) => {
							void setState({ size: PAGE_SIZES.find((n) => n === size) ?? null, page: null });
						}}
					/>
				</>
			) : (
				<ErrorState error={listed.error} what="resources" rpc={listWorkspaceResources} onRetry={listed.query.refetch} />
			)}
		</ResourcesCard>
	);
}
