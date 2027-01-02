import { useQuery as useConnectQuery, useTransport } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { listRegions } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { RegionAvailability, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { useQueryStates } from "nuqs";

import { workspaceMembersOptions } from "@/hooks/complete-members";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useNow } from "@/hooks/useNow";
import { useMyScopes } from "@/hooks/useMyScopes";
import { userLabel } from "@/lib/user";

import type { ResourceCellValues } from "./cells";
import { resourceColumns } from "./columns";
import { resourcesOrder, shownDrafts, statusCounts, statusInput, useResourceFacets } from "./query";
import {
	ALL,
	CLEARED_FILTERS,
	draftRows,
	regionNames,
	DRAFT,
	FILTER_URL_KEYS,
	filtersActive,
	FIRST_PAGES,
	tableParsers,
	typeInput,
} from "./table";

const NOW_TICK_MS = 60_000;

/** The search, filters, sort and facet counts that every list of the workspace's resources shares. */
export function useResourceView(orgId: string, workspaceId: string) {
	const { environments, active } = useEnvironments();
	const nowMs = useNow(NOW_TICK_MS).getTime();
	const { drafts: saved } = useDrafts(orgId, workspaceId, active?.id);
	const configQuery = useConnectQuery(getConfig, {}, { enabled: saved.length > 0 });
	const regionsQuery = useConnectQuery(
		listRegions,
		{ environmentId: active?.id ?? "" },
		{ enabled: active !== undefined },
	);
	const drafts =
		active === undefined
			? []
			: draftRows(
					saved,
					active.id,
					configQuery.data?.serviceDefaults,
					configQuery.data?.defaultRegion ?? "",
					regionsQuery.data?.regions,
				);
	const transport = useTransport();
	const { holds } = useMyScopes();
	const members = useQuery({
		...workspaceMembersOptions(transport, workspaceId),
		enabled: holds(orgId, workspaceId, Scope.READ),
	});
	const creators = new Map(
		(members.data?.members ?? []).map((m) => [m.userId, userLabel({ name: m.userName, email: m.userEmail })]),
	);
	const columns = useMemo(() => resourceColumns(), []);
	const parsers = useMemo(() => tableParsers(columns), [columns]);
	const [state, setState] = useQueryStates(parsers, { history: "replace", urlKeys: FILTER_URL_KEYS });
	const filter = { query: state.query, status: state.status, region: state.region, type: state.type };
	const setFilter = (patch: Partial<typeof filter>) => {
		void setState({ ...patch, ...FIRST_PAGES });
	};
	const clearFilters = () => {
		void setState({ ...CLEARED_FILTERS, ...FIRST_PAGES });
	};

	// A volume that is in use is listed only when the type filter asks for volumes.
	const hidesAttachedVolumes = filter.type !== "volume" && active !== undefined;

	// The counts ignore the status filter, as the region counts do.
	const counted = {
		workspaceId,
		query: filter.query.trim(),
		region: filter.region === ALL ? "" : filter.region,
		type: typeInput(filter.type),
		attachedVolumesEnvironmentId: active?.id ?? "",
		hideAttachedVolumes: hidesAttachedVolumes,
	};
	const draftsOnly = filter.status === DRAFT;
	const facets = useResourceFacets(counted, filter.region === ALL ? undefined : { ...counted, region: "" });
	const draftCount = shownDrafts(drafts, { ...filter, status: DRAFT }, regionNames).length;
	const counts = statusCounts(facets.total, facets.facets, draftCount);

	// The environment's online regions and the regions of drafts are choices even before a resource runs there.
	const choices = new Set(
		(regionsQuery.data?.regions ?? [])
			.filter((r) => r.availability !== RegionAvailability.OFFLINE)
			.map((r) => r.region),
	);
	for (const draft of drafts) for (const name of draft.regions) choices.add(name);
	for (const r of facets.facets?.regions ?? []) choices.add(r.region);
	if (filter.region !== ALL) choices.add(filter.region);
	const regionOptions = [
		{ value: ALL, label: "All regions", ...(facets.allRegions === undefined ? {} : { count: facets.allRegions }) },
		...[...choices].map((name) => ({
			value: name,
			label: name,
			count: facets.facets?.regions.find((r) => r.region === name)?.count ?? 0,
		})),
	];

	const cells: Pick<ResourceCellValues, "orgId" | "workspaceId" | "environments" | "active" | "nowMs" | "creators"> = {
		orgId,
		workspaceId,
		environments,
		active,
		nowMs,
		creators,
	};
	return {
		cells,
		drafts,
		// A draft with no region of its own is in the default one, which the config names.
		draftsPending: configQuery.isLoading,
		state,
		setState,
		filter,
		setFilter,
		setSort: (sort: typeof state.sort) => {
			void setState({ sort, ...FIRST_PAGES });
		},
		clearFilters,
		hasFilters: filtersActive(filter),
		draftsOnly,
		hidesAttachedVolumes,
		facets: facets.facets,
		counts,
		regionOptions,
		/** The request of one type's list: the filters and sort of the view with that type. */
		listInput: (type: ResourceType) => ({
			...counted,
			type,
			...resourcesOrder(state.sort, active?.id),
			...statusInput(filter.status),
		}),
	};
}

export type ResourceView = ReturnType<typeof useResourceView>;
