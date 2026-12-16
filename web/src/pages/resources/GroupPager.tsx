import { Pager } from "@/components/design/Pager";
import { useShownPage } from "@/hooks/useTokenPage";
import { tokenPageLabel } from "@/lib/paging";

import type { ResourceGroup } from "./query";
import { groupPageSizes } from "./table";

/** The pager under one group of the dashboard's resources card; `extra` counts rows the group shows that the server did not list, such as drafts. */
export function GroupPager({
	group,
	defaultSize,
	extra = 0,
}: {
	group: ResourceGroup;
	defaultSize: number;
	extra?: number;
}) {
	const { pager, resources, size, total, query } = group;
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, size, resources.length + extra, total === undefined ? undefined : total + extra),
		query.isPlaceholderData,
	);
	return (
		<Pager
			{...pager}
			{...shown}
			total={resources.length + extra}
			pageSizes={groupPageSizes(defaultSize)}
			pageSize={size}
			onPageSize={group.setSize}
		/>
	);
}
