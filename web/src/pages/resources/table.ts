import type { ColumnSort, ColumnVisibilityState } from "@tanstack/react-table";
import { createParser, parseAsNumberLiteral, parseAsString, parseAsStringLiteral } from "nuqs";
import type { CronDeploymentSpec, Deployment, ServiceDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceStatus, ResourceType, type RegionInfo, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { cronSchedule } from "@/lib/cron";
import { deploymentImage, getCronSpec, getServiceSpec, regionTarget } from "@/lib/deployment-utils";
import { draftRegions, draftSizing, type Draft, type ServiceSizing } from "@/lib/drafts";
import { imageName, imageVersion } from "@/lib/image";
import { parseCpuMilli, parseMemMi } from "@/lib/quantity";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { environmentDomain, environmentStatus, rolloutState, type Rollout } from "@/lib/resource-status";
import { pageTokensParser } from "@/lib/paging";
import { sortParser } from "@/lib/sort-parser";
import { readyMs, tsMs } from "@/lib/time";

export const ALL = "all";
export const NOT_DEPLOYED = "not-deployed";
export const PAGE_SIZES = [25, 50, 100] as const;

export const DRAFT = "draft";

export const STATUS_FILTERS: {
	value: string;
	label: string;
	status?: ResourceStatus;
}[] = [
	{ value: "healthy", label: "Healthy", status: ResourceStatus.HEALTHY },
	{ value: "deploying", label: "Deploying", status: ResourceStatus.DEPLOYING },
	{ value: "degraded", label: "Degraded", status: ResourceStatus.DEGRADED },
	{ value: "unavailable", label: "Unavailable", status: ResourceStatus.UNAVAILABLE },
	{ value: "unknown", label: "Unknown", status: ResourceStatus.UNKNOWN },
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
	tag: string;
	ready: number;
	desired: number;
	regions: string[];
	note: string;
	deployedMs: number;
	spec: ServiceDeploymentSpec | CronDeploymentSpec | undefined;
	/** The schedule in words for a cron job, "—" before it has one; undefined for a service. */
	schedule: string | undefined;
}

export interface ResourceRow {
	resource: Resource;
	cells: Map<string, EnvCell>;
	cpuMilli: number;
	memMi: number;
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

function envCell(resource: Resource, environment: Environment, deployments: Deployment[]): EnvCell | undefined {
	const status = environmentStatus(resource, environment.id);
	const first = status?.regions[0];
	if (status === undefined) return undefined;
	const activeId = first?.servingDeploymentId === "" ? first.deploymentId : first?.servingDeploymentId;
	const active =
		deployments.find((d) => d.id === activeId) ?? deployments.find((d) => d.environmentId === environment.id);
	const image = active === undefined ? "" : deploymentImage(active);
	return {
		status: status.status,
		rollout: rolloutState(status.regions),
		tag: image === "" ? "" : imageVersion(image),
		ready: status.regions.reduce((n, r) => n + r.readyReplicas, 0),
		desired: status.regions.reduce((n, r) => n + r.desiredReplicas, 0),
		regions: status.regions.map((r) => r.region),
		note: status.regions.find((r) => (r.message ?? "") !== "")?.message ?? "",
		deployedMs: active === undefined ? 0 : (readyMs(active) ?? 0),
		spec: active === undefined ? undefined : (getServiceSpec(active) ?? getCronSpec(active)),
		schedule: resource.type === ResourceType.CRON ? cronSchedule(resource, environment.id, active) || "—" : undefined,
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
		const configured = spec?.case === "service" || spec?.case === "cron" ? spec.value.regions : undefined;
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
			cpuMilli: parseCpuMilli(size?.cpu ?? ""),
			memMi: parseMemMi(size?.memory ?? ""),
			replicas: minReplicas === undefined || maxReplicas === undefined ? null : { min: minReplicas, max: maxReplicas },
			address: environmentDomain(resource, activeEnvironmentId),
			image: latest === undefined ? "" : imageName(deploymentImage(latest)),
			createdMs: tsMs(resource.createdAt),
		};
	});
}

export function draftRows(
	drafts: readonly Draft[],
	environmentId: string,
	defaults: ServiceSizing | undefined,
	regions: readonly RegionInfo[],
	defaultRegion: string,
): DraftRow[] {
	return drafts.map((draft) => {
		const size = defaults === undefined ? undefined : draftSizing(draft, defaults);
		return {
			draft,
			environmentId,
			regions: draftRegions(draft, regions, defaultRegion),
			cells: new Map(),
			cpuMilli: parseCpuMilli(size?.cpu ?? ""),
			memMi: parseMemMi(size?.memory ?? ""),
			replicas: size === undefined ? null : { min: size.replicas, max: size.replicas },
			address: null,
			image: imageName(draft.image),
			createdMs: draft.createdMs,
		};
	});
}

export function cellSummary(
	cell: Pick<EnvCell, "ready" | "desired" | "regions"> & { schedule?: string | undefined },
): string {
	if (cell.regions.length === 0) return "no region";
	const [first = "", ...rest] = cell.regions;
	const more = rest.length > 0 ? ` +${rest.length.toString()}` : "";
	const lead = cell.schedule ?? `${cell.ready.toString()}/${cell.desired.toString()}`;
	return `${lead}, ${first}${more}`;
}

export function replicasLabel(row: ListRow): string | null {
	if (row.replicas === null) return null;
	const { min, max } = row.replicas;
	return min === max ? min.toString() : `${min.toString()}–${max.toString()}`;
}

export const ENV_PREFIX = "env-";

export function linkEnvironment(row: ResourceRow, environments: Environment[], active: Environment | undefined) {
	if (active !== undefined && row.cells.has(active.id)) return active;
	return environments.find((e) => row.cells.has(e.id)) ?? active;
}

export interface TableColumn {
	id: string;
	accessorFn?: unknown;
	enableSorting?: boolean;
	enableHiding?: boolean;
	meta?: { defaultHidden?: boolean };
}

const COLS_SEPARATOR = ",";

export const FILTER_URL_KEYS = { query: "q" };

export const TYPE_FILTERS: { value: string; type: ResourceType; label: string }[] = [
	{ value: "service", type: ResourceType.SERVICE, label: "Service" },
	{ value: "cron", type: ResourceType.CRON, label: "Cron job" },
	{ value: "database", type: ResourceType.DATABASE, label: "Database" },
	{ value: "cache", type: ResourceType.CACHE, label: "Cache" },
	{ value: "queue", type: ResourceType.QUEUE, label: "Queue" },
	{ value: "blob", type: ResourceType.BLOB, label: "Blob storage" },
	{ value: "function", type: ResourceType.FUNCTION, label: "Function" },
];

export const FILTER_PARSERS = {
	query: parseAsString.withDefault(""),
	status: parseAsStringLiteral([ALL, ...STATUS_FILTERS.map((f) => f.value)]).withDefault(ALL),
	region: parseAsString.withDefault(ALL),
	type: parseAsStringLiteral([ALL, ...TYPE_FILTERS.map((f) => f.value)]).withDefault(ALL),
};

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
		id: columns.find((c) => c.id.startsWith(ENV_PREFIX))?.id ?? "name",
		desc: false,
	};
}

function hideable(columns: readonly TableColumn[]): TableColumn[] {
	return columns.filter((c) => c.enableHiding !== false);
}

function visibleIds(columns: readonly TableColumn[], visibility: ColumnVisibilityState): string {
	return hideable(columns)
		.filter((c) => visibility[c.id] !== false)
		.map((c) => c.id)
		.join(COLS_SEPARATOR);
}

function defaultVisibility(columns: readonly TableColumn[]): ColumnVisibilityState {
	return Object.fromEntries(hideable(columns).map((c) => [c.id, c.meta?.defaultHidden !== true]));
}

export function sortableIds(columns: readonly TableColumn[]): string[] {
	return columns.filter((c) => c.accessorFn !== undefined && c.enableSorting !== false).map((c) => c.id);
}

export function tableParsers(columns: readonly TableColumn[]) {
	return {
		...FILTER_PARSERS,
		sort: sortParser(sortableIds(columns), defaultSort(columns)),
		page: pageTokensParser,
		size: parseAsNumberLiteral(PAGE_SIZES).withDefault(PAGE_SIZES[0]),
		cols: createParser<ColumnVisibilityState>({
			parse: (raw) => {
				const wanted = new Set(raw.split(COLS_SEPARATOR));
				return Object.fromEntries(hideable(columns).map((c) => [c.id, wanted.has(c.id)]));
			},
			serialize: (visibility) => visibleIds(columns, visibility),
			eq: (a, b) => visibleIds(columns, a) === visibleIds(columns, b),
		}).withDefault(defaultVisibility(columns)),
	};
}
