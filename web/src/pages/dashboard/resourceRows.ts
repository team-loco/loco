import { ResourceType, type RegionInfo, type ResourceFacets } from "@gen/loco/resource/v1/resource_pb";

import { DRAFT_RANK, draftIsPublic, draftRegions, type Draft } from "@/lib/drafts";
import { primaryDomain, statusRank } from "@/lib/resource-status";
import { createSerializer } from "nuqs";

import { FILTER_PARSERS, FILTER_URL_KEYS } from "@/pages/resources/table";

import { configuredCron, describeSchedule } from "@/lib/cron";
import { getCronSpec } from "@/lib/deployment-utils";

import type { EnvResource, RegionReplicas } from "./useDashboardData";

export interface DraftItem {
	draft: Draft;
	regions: RegionReplicas[];
}

export type DashboardItem = EnvResource | DraftItem;

export function isDraftItem(item: DashboardItem): item is DraftItem {
	return "draft" in item;
}

export function draftItems(
	drafts: readonly Draft[],
	regions: readonly RegionInfo[],
	defaultRegion: string,
): DraftItem[] {
	return drafts.map((draft) => ({
		draft,
		regions: draftRegions(draft, regions, defaultRegion).map((region) => ({ region, desired: 0, ready: 0 })),
	}));
}

export function itemKey(item: DashboardItem): string {
	return isDraftItem(item) ? item.draft.id : item.resource.id;
}

export function itemName(item: DashboardItem): string {
	return isDraftItem(item) ? item.draft.name : item.resource.name;
}

export function itemRank(item: DashboardItem): number {
	return isDraftItem(item) ? DRAFT_RANK : statusRank(item.status);
}

export function itemIsPublic(item: DashboardItem): boolean {
	return isDraftItem(item) ? draftIsPublic(item.draft) : primaryDomain(item.resource, item.environmentId) !== null;
}

/** A cron job's schedule in words, from its configuration or else its newest deployment. */
export function itemSchedule(item: EnvResource): string {
	const schedule =
		configuredCron(item.resource, item.environmentId)?.schedule ??
		(item.last === undefined ? undefined : getCronSpec(item.last)?.schedule);
	return schedule === undefined ? "" : describeSchedule(schedule);
}

export const ALL = "all";

export const TYPE_FILTERS: { value: string; type: ResourceType; label: string }[] = [
	{ value: "service", type: ResourceType.SERVICE, label: "Service" },
	{ value: "database", type: ResourceType.DATABASE, label: "Database" },
	{ value: "cache", type: ResourceType.CACHE, label: "Cache" },
	{ value: "queue", type: ResourceType.QUEUE, label: "Queue" },
	{ value: "blob", type: ResourceType.BLOB, label: "Blob storage" },
	{ value: "function", type: ResourceType.FUNCTION, label: "Function" },
	{ value: "cron", type: ResourceType.CRON, label: "Cron job" },
];

/** The request type of a type filter value; unspecified for All. */
export function typeInput(value: string): ResourceType {
	return TYPE_FILTERS.find((o) => o.value === value)?.type ?? ResourceType.UNSPECIFIED;
}

/** The type filter's options with the facet count of each type. */
export function typeOptions(facets: ResourceFacets | undefined) {
	const all = facets?.types.reduce((n, c) => n + c.count, 0);
	return [
		{ value: ALL, label: "All types", ...(all === undefined ? {} : { count: all }) },
		...TYPE_FILTERS.map((o) => ({
			value: o.value,
			label: o.label,
			count: facets?.types.find((t) => t.type === o.type)?.count ?? 0,
		})),
	];
}

export interface RowFilter {
	status: string;
	type: string;
	region: string;
	query: string;
}

const serializeFilter = createSerializer(FILTER_PARSERS, { urlKeys: FILTER_URL_KEYS });

export function viewAllSearch(envName: string, filter: RowFilter): string {
	return serializeFilter(new URLSearchParams({ env: envName }), {
		query: filter.query.trim(),
		status: filter.status,
		region: filter.region,
		type: filter.type,
	});
}
