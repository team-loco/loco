import { GlobeIcon } from "lucide-react";
import type { ReactNode } from "react";

import { FilterMenu } from "@/components/design/FilterMenu";
import { Section } from "@/components/design/Page";

import { ResourceSearch, StatusFilter } from "./ResourceFilters";
import { typeOptions } from "./table";
import type { ResourceView } from "./useResourceView";

/** The card around a list of resources, with the status, type and region filters and the search that view holds. */
export function ResourcesCard({
	view,
	title,
	count,
	actions,
	types,
	children,
}: {
	view: ResourceView;
	/** Heads the card with this title and `count`. */
	title?: string;
	/** The number beside the title; none while it is unknown. */
	count?: number | undefined;
	/** Controls in the title's row. */
	actions?: ReactNode;
	/** The type filter's options. */
	types: ReturnType<typeof typeOptions>;
	children: ReactNode;
}) {
	const { filter, setFilter } = view;
	const filters = (
		<>
			<StatusFilter
				counts={view.counts}
				status={filter.status}
				onStatus={(status) => {
					setFilter({ status });
				}}
			/>
			<FilterMenu
				label="Type"
				value={filter.type}
				options={types}
				onChange={(type) => {
					setFilter({ type });
				}}
			/>
			<FilterMenu
				label="Region"
				icon={<GlobeIcon />}
				value={filter.region}
				options={view.regionOptions}
				onChange={(region) => {
					setFilter({ region });
				}}
			/>
		</>
	);
	return (
		<Section
			title={title}
			count={count}
			actions={actions}
			filters={filters}
			search={
				<ResourceSearch
					query={filter.query}
					onQuery={(query) => {
						setFilter({ query });
					}}
				/>
			}
		>
			{children}
		</Section>
	);
}
