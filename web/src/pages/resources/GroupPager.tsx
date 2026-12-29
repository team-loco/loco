import { Pager } from "@/components/design/Pager";
import { useShownPage } from "@/hooks/useTokenPage";
import { tokenPageLabel } from "@/lib/paging";

import type { ResourceGroup } from "./query";
import { GROUP_PAGE_SIZES } from "./table";

/** The pager under one group of the resources card; `extra` counts rows the group shows that the server did not list, such as drafts. */
export function GroupPager({ group, extra = 0 }: { group: ResourceGroup; extra?: number }) {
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
			label={group.loading ? "" : shown.label}
			total={resources.length + extra}
			pageSizes={GROUP_PAGE_SIZES[group.kind]}
			pageSize={size}
			loading={group.loading}
			onPageSize={group.setSize}
		/>
	);
}
