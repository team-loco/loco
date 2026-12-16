import { SearchXIcon, XIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";

import type { ResourceView } from "./useResourceView";

/** What a resource list shows when the view's search and filters match nothing, with a way to clear the filters. */
export function NoResourcesMatch({ view }: { view: ResourceView }) {
	return (
		<EmptyState
			icon={<SearchXIcon />}
			title="No resources match"
			query={view.filter.query.trim()}
			action={
				view.hasFilters && (
					<Button variant="outline" onClick={view.clearFilters}>
						<XIcon />
						Clear filters
					</Button>
				)
			}
		/>
	);
}
