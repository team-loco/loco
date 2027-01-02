import type { VisibilityColumn } from "@/components/design/column-visibility";
import { functionalUpdate, type ColumnSort, type Updater } from "@tanstack/react-table";
import { parseAsString, parseAsStringLiteral } from "nuqs";
import type { JobDeploymentSpec, Deployment, ServiceDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import {
	ResourceStatus,
	ResourceType,
	type RegionInfo,
	type Resource,
	type ResourceFacets,
} from "@gen/loco/resource/v1/resource_pb";

import { jobSchedule } from "@/lib/job";
import { deploymentImage, getJobSpec, getServiceSpec, regionTarget } from "@/lib/deployment-utils";
import {
	draftRegions,
	draftSizing,
	draftSource,
	isStorageDraft,
	storageRegion,
	type Draft,
	type ServiceSizing,
} from "@/lib/drafts";
import { parseCpuMilli, parseMemMi } from "@/lib/quantity";
import { configuredRegions, resourceConfiguration, storedRegion } from "@/lib/resource-regions";
import { environmentDomain, environmentStatus, rolloutState, type Rollout } from "@/lib/resource-status";
import { pageTokensParser } from "@/lib/paging";
import { sortParser } from "@/lib/sort-parser";
import { readyMs, tsMs } from "@/lib/time";

export const ALL = "all";
export const NOT_DEPLOYED = "not-deployed";
/** The page sizes each group of the resources page offers, its default first; job activity reads at most 50 jobs. */
export const GROUP_PAGE_SIZES = {
	service: [25, 50, 100],
	job: [10, 25, 50],
	bucket: [10, 25, 50, 100],
	volume: [10, 25, 50, 100],
} as const satisfies Record<string, readonly number[]>;

export type GroupKind = keyof typeof GROUP_PAGE_SIZES;

/** The URL keys of each group's page, page size and columns. */
export const GROUP_PARAMS = {
	service: { page: "page", size: "size", cols: "cols" },
	job: { page: "jobPage", size: "jobSize", cols: "jobCols" },
	bucket: { page: "bucketPage", size: "bucketSize", cols: "bucketCols" },
	volume: { page: "volumePage", size: "volumeSize", cols: "volumeCols" },
} as const;

/** The URL state that takes every group back to its first page. */
export const FIRST_PAGES = { page: null, jobPage: null, bucketPage: null, volumePage: null };

export const DRAFT = "draft";

type FilterStatus = Exclude<ResourceStatus, ResourceStatus.UNSPECIFIED>;

/** Every API status has a filter; a new ResourceStatus fails the type check until it is listed. */
const API_STATUS_FILTERS: Record<FilterStatus, { value: string; label: string; status: FilterStatus }> = {
	[ResourceStatus.HEALTHY]: { value: "healthy", label: "Healthy", status: ResourceStatus.HEALTHY },
	[ResourceStatus.DEPLOYING]: { value: "deploying", label: "Deploying", status: ResourceStatus.DEPLOYING },
	[ResourceStatus.DEGRADED]: { value: "degraded", label: "Degraded", status: ResourceStatus.DEGRADED },
	[ResourceStatus.UNAVAILABLE]: { value: "unavailable", label: "Unavailable", status: ResourceStatus.UNAVAILABLE },
	[ResourceStatus.UNKNOWN]: { value: "unknown", label: "Unknown", status: ResourceStatus.UNKNOWN },
	[ResourceStatus.PAUSED]: { value: "paused", label: "Paused", status: ResourceStatus.PAUSED },
	[ResourceStatus.DELETING]: { value: "deleting", label: "Being deleted", status: ResourceStatus.DELETING },
};

export const STATUS_FILTERS: {
	value: string;
	label: string;
	status?: ResourceStatus;
}[] = [
	...Object.values(API_STATUS_FILTERS),
	{ value: NOT_DEPLOYED, label: "Not deployed" },
	{ value: DRAFT, label: "Draft" },
];

/** The status filters that match something, plus the selected one. */
export function visibleStatusFilters(counts: ReadonlyMap<string, number>, selected: string): typeof STATUS_FILTERS {
	return STATUS_FILTERS.filter((f) => (counts.get(f.value) ?? 0) > 0 || f.value === selected);
}

export interface EnvCell {
	status: ResourceStatus;
	rollout: Rollout | undefined;
	image: string;
	ready: number;
	desired: number;
	regions: string[];
	note: string;
	deployedMs: number;
	spec: ServiceDeploymentSpec | JobDeploymentSpec | undefined;
	/** The deployment the cell's tag, time and spec come from. */
	deployment: Deployment | undefined;
	/** The schedule in words for a job, "—" before it has one; undefined for a service. */
	schedule: string | undefined;
	/** The region a bucket or volume is stored in; undefined for other types. */
	storageRegion: string | undefined;
}

export interface ResourceRow {
	resource: Resource;
	cells: Map<string, EnvCell>;
	/** The resource's loaded deployments, newest first. */
	deployments: Deployment[];
	/** Whether a current deployment of the resource is still loading, so its image and deploy time are not known yet. */
	deploymentsPending: boolean;
	replicas: { min: number; max: number } | null;
	address: string | null;
	image: string;
	createdMs: number;
}

export interface DraftRow extends Omit<ResourceRow, "resource"> {
	draft: Draft;
	environmentId: string;
	regions: string[];
}

export type ListRow = ResourceRow | DraftRow;

export function isDraftRow(row: ListRow): row is DraftRow {
	return "draft" in row;
}

export function rowName(row: ListRow): string {
	return isDraftRow(row) ? row.draft.name : row.resource.name;
}

function newestFirst(a: Deployment, b: Deployment): number {
	return tsMs(b.createdAt) - tsMs(a.createdAt);
}

/** Whether a resource stores data and runs no image. */
export function isStorage({ type }: Resource): boolean {
	return type === ResourceType.BUCKET || type === ResourceType.VOLUME;
}

function envCell(resource: Resource, environment: Environment, deployments: Deployment[]): EnvCell | undefined {
	const status = environmentStatus(resource, environment.id);
	const first = status?.regions[0];
	if (status === undefined) return undefined;
	const activeId = first?.servingDeploymentId === "" ? first.deploymentId : first?.servingDeploymentId;
	const active =
		deployments.find((d) => d.id === activeId) ?? deployments.find((d) => d.environmentId === environment.id);
	const image = active === undefined ? "" : deploymentImage(active);
	const stored = storedRegion(resource, environment.id);
	return {
		status: status.status,
		rollout: rolloutState(status.regions),
		image,
		ready: status.regions.reduce((n, r) => n + r.readyReplicas, 0),
		desired: status.regions.reduce((n, r) => n + r.desiredReplicas, 0),
		regions: stored === undefined ? status.regions.map((r) => r.region) : [stored],
		note: status.regions.find((r) => (r.message ?? "") !== "")?.message ?? "",
		deployedMs: active === undefined ? 0 : (readyMs(active) ?? 0),
		spec: active === undefined ? undefined : (getServiceSpec(active) ?? getJobSpec(active)),
		deployment: active,
		schedule: resource.type === ResourceType.JOB ? jobSchedule(resource, environment.id, active) || "—" : undefined,
		storageRegion: stored,
	};
}

function resourceSizing(resource: Resource, cells: Map<string, EnvCell>, environmentId: string | undefined) {
	const ids =
		environmentId === undefined
			? [...new Set([...resource.environments.map((configuration) => configuration.environmentId), ...cells.keys()])]
			: [environmentId];
	const sizes = ids.map((id) => {
		const spec = resourceConfiguration(resource, id)?.spec?.spec;
		const region = configuredRegions(resource, id)[0];
		const configured = spec?.case === "service" || spec?.case === "job" ? spec.value.regions : undefined;
		const target = region === undefined ? undefined : configured?.[region];
		const runningSpec = cells.get(id)?.spec;
		const firstRunning = Object.keys(runningSpec?.regions ?? {}).toSorted()[0];
		const running =
			(region === undefined ? undefined : regionTarget(runningSpec, region)) ?? regionTarget(runningSpec, firstRunning);
		return running ?? target;
	});
	return sizes
		.filter((size) => size !== undefined)
		.toSorted(
			(a, b) =>
				parseCpuMilli(b.cpu ?? "") - parseCpuMilli(a.cpu ?? "") ||
				parseMemMi(b.memory ?? "") - parseMemMi(a.memory ?? ""),
		)[0];
}

export function buildRows(
	resources: Resource[],
	deployments: Deployment[][],
	environments: Environment[],
	activeEnvironmentId: string | undefined,
	pending: readonly boolean[] = [],
): ResourceRow[] {
	return resources.map((resource, i) => {
		const mine = (deployments[i] ?? []).toSorted(newestFirst);
		const cells = new Map<string, EnvCell>();
		for (const env of environments) {
			const cell = envCell(resource, env, mine);
			if (cell !== undefined) cells.set(env.id, cell);
		}
		const size = resourceSizing(resource, cells, activeEnvironmentId);
		const minReplicas = size?.minReplicas;
		const maxReplicas = size?.maxReplicas;
		const latest = mine[0];
		return {
			resource,
			cells,
			deployments: mine,
			deploymentsPending: pending[i] ?? false,
			replicas: minReplicas === undefined || maxReplicas === undefined ? null : { min: minReplicas, max: maxReplicas },
			address: isStorage(resource) ? null : environmentDomain(resource, activeEnvironmentId),
			image: latest === undefined ? "" : deploymentImage(latest),
			createdMs: tsMs(resource.createdAt),
		};
	});
}

export function draftRows(
	drafts: readonly Draft[],
	environmentId: string,
	defaults: ServiceSizing | undefined,
	defaultRegion: string,
	listed: readonly RegionInfo[] | undefined,
): DraftRow[] {
	const regionsOf = (draft: Draft) => {
		if (!isStorageDraft(draft)) return draftRegions(draft, defaultRegion);
		const region = storageRegion(draft, listed, defaultRegion);
		return region === "" ? [] : [region];
	};
	return drafts.map((draft) => {
		const size = defaults === undefined ? undefined : draftSizing(draft, defaults);
		return {
			draft,
			environmentId,
			regions: regionsOf(draft),
			cells: new Map(),
			deployments: [],
			deploymentsPending: false,
			replicas: size === undefined ? null : { min: size.replicas, max: size.replicas },
			address: null,
			image: draftSource(draft),
			createdMs: draft.createdMs,
		};
	});
}

/** The regions a row runs in, across its environments; a draft's chosen regions. */
export function regionNames(row: ListRow): string[] {
	if (isDraftRow(row)) return row.regions;
	return [...new Set([...row.cells.values()].flatMap((cell) => cell.regions))];
}

/** The buckets among the rows that the environment holds; usage reads name only these. */
export function environmentBucketIds(rows: readonly ResourceRow[], environmentId: string): string[] {
	return rows
		.filter((row) => row.resource.type === ResourceType.BUCKET && row.cells.has(environmentId))
		.map((row) => row.resource.id);
}

export function replicasLabel(row: ListRow): string | null {
	if (row.replicas === null) return null;
	const { min, max } = row.replicas;
	return min === max ? min.toString() : `${min.toString()}–${max.toString()}`;
}

/** The options a table that sorts on the server takes for its sort state. */
export function serverSorting(sorting: ColumnSort[], onSort: (sort: ColumnSort) => void) {
	return {
		manualSorting: true,
		state: { sorting },
		onSortingChange: (updater: Updater<ColumnSort[]>) => {
			const next = functionalUpdate(updater, sorting)[0];
			if (next !== undefined) onSort(next);
		},
	} as const;
}

export function linkEnvironment(row: ResourceRow, environments: Environment[], active: Environment | undefined) {
	if (active !== undefined && row.cells.has(active.id)) return active;
	return environments.find((e) => row.cells.has(e.id)) ?? active;
}

export interface TableColumn extends VisibilityColumn {
	accessorFn?: unknown;
	enableSorting?: boolean;
}

export const FILTER_URL_KEYS = { query: "q" };

export const TYPE_FILTERS: { value: string; type: ResourceType; label: string }[] = [
	{ value: "service", type: ResourceType.SERVICE, label: "Service" },
	{ value: "job", type: ResourceType.JOB, label: "Job" },
	{ value: "database", type: ResourceType.DATABASE, label: "Database" },
	{ value: "cache", type: ResourceType.CACHE, label: "Cache" },
	{ value: "queue", type: ResourceType.QUEUE, label: "Queue" },
	{ value: "bucket", type: ResourceType.BUCKET, label: "Bucket" },
	{ value: "volume", type: ResourceType.VOLUME, label: "Volume" },
];

export const FILTER_PARSERS = {
	query: parseAsString.withDefault(""),
	status: parseAsStringLiteral([ALL, ...STATUS_FILTERS.map((f) => f.value)]).withDefault(ALL),
	region: parseAsString.withDefault(ALL),
	type: parseAsStringLiteral([ALL, ...TYPE_FILTERS.map((f) => f.value)]).withDefault(ALL),
};

/** The request type of a type filter value; unspecified for All. */
export function typeInput(value: string): ResourceType {
	return TYPE_FILTERS.find((o) => o.value === value)?.type ?? ResourceType.UNSPECIFIED;
}

/**
 * How many rows a group's loading placeholder holds: the facet count capped at the page size, and nothing for a type the
 * facets count none of. Before the facets load only services claim rows, the type nearly every workspace has.
 * `hidden` is how many of the counted rows the view leaves out.
 */
export function placeholderRows(
	facets: ResourceFacets | undefined,
	kind: GroupKind,
	pageSize: number,
	hidden = 0,
): number {
	if (facets === undefined) return kind === "service" ? DEFAULT_PLACEHOLDER_ROWS : 0;
	const type = TYPE_FILTERS.find((o) => o.value === kind)?.type;
	const count = facets.types.find((t) => t.type === type)?.count ?? 0;
	return Math.min(count - hidden, pageSize);
}

export const DEFAULT_PLACEHOLDER_ROWS = 5;

/** The type filter's options with the facet count of each type. */
export function typeOptions(facets: ResourceFacets | undefined) {
	// All types leaves out the volumes in use, which the Volume type lists.
	const all = facets === undefined ? undefined : facets.types.reduce((n, c) => n + c.count, -facets.attachedVolumes);
	return [
		{ value: ALL, label: "All types", ...(all === undefined ? {} : { count: all }) },
		...TYPE_FILTERS.map((o) => ({
			value: o.value,
			label: o.label,
			count: facets?.types.find((t) => t.type === o.type)?.count ?? 0,
		})),
	];
}

export interface Filters {
	query: string;
	status: string;
	region: string;
	type: string;
}

/** The URL state that clears every filter. */
export const CLEARED_FILTERS = { query: null, status: null, region: null, type: null };

/** Whether any filter differs from its default. */
export function filtersActive(filter: Filters): boolean {
	return (
		filter.query.trim() !== FILTER_PARSERS.query.defaultValue ||
		(["status", "region", "type"] as const).some((key) => filter[key] !== FILTER_PARSERS[key].defaultValue)
	);
}

function defaultSort(columns: readonly TableColumn[]): ColumnSort {
	return {
		id: columns.some((c) => c.id === "status") ? "status" : "name",
		desc: false,
	};
}

export function sortableIds(columns: readonly TableColumn[]): string[] {
	return columns.filter((c) => c.accessorFn !== undefined && c.enableSorting !== false).map((c) => c.id);
}

export function tableParsers(columns: readonly TableColumn[]) {
	return {
		...FILTER_PARSERS,
		sort: sortParser(sortableIds(columns), defaultSort(columns)),
		page: pageTokensParser,
		jobPage: pageTokensParser,
		bucketPage: pageTokensParser,
		volumePage: pageTokensParser,
	};
}
