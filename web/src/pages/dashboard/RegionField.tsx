import { useQuery } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { PartialError } from "@/components/design/ErrorState";
import { Field } from "@/components/design/Field";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";

import { namedResources, type DashboardScope } from "./widgets";
import { getErrorMessage } from "@/lib/error-handler";

/** The option for every region; a region's name holds no space. */
const EVERY = "every region";

/** One region of the widget's resource, or all of them. */
export function RegionField({
	label,
	value,
	widget,
	scope,
	disabled,
	onChange,
}: {
	label: string;
	value: string;
	widget: DashboardWidget;
	scope: DashboardScope;
	disabled: boolean;
	onChange: (value: string) => void;
}) {
	const { workspaceId, environmentId } = scope;
	const resourceIds = [...namedResources(widget)];
	const listed = useQuery(
		listWorkspaceResources,
		{ workspaceId, environmentId, resourceIds, pageSize: 1, includeFacets: true },
		{ enabled: resourceIds.length > 0 },
	);
	const found = resourceIds.length === 0 ? [] : (listed.data?.facets?.regions.map((r) => r.region) ?? []);
	// A stored region the resource has left stays a choice.
	const regions = [...new Set([...found, value])].filter(Boolean).toSorted();
	return (
		<Field label={label}>
			<SegmentedChoice
				label={label}
				options={[{ value: EVERY, label: "All" }, ...regions.map((r) => ({ value: r, label: r }))]}
				value={value === "" ? EVERY : value}
				disabled={disabled}
				onChange={(picked) => {
					onChange(picked === EVERY ? "" : picked);
				}}
				className="flex w-auto grid-cols-none flex-wrap"
			/>
			{listed.error !== null && (
				<PartialError
					title="Couldn’t load the regions"
					detail={getErrorMessage(listed.error)}
					error={listed.error}
					onRetry={listed.refetch}
				/>
			)}
		</Field>
	);
}
