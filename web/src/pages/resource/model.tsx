import { type ReactNode, useState } from "react";
import { useHeldReads } from "@/hooks/useHeldError";
import { withCode } from "@/components/design/InlineCode";
import { formatShortId } from "@/lib/utils";
import { createQueryOptions, skipToken, useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueries, useQueryClient, type QueryClient } from "@tanstack/react-query";
import type { Transport } from "@connectrpc/connect";
import { getDeployment, listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import {
	DeploymentListView,
	DeploymentStatus,
	type Deployment,
	type ProblemFacts,
} from "@gen/loco/deployment/v1/deployment_pb";
import type { Secret } from "@gen/loco/secret/v1/secret_pb";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import {
	ProblemSeverity,
	ResourceStatus,
	type EnvironmentStatus,
	type RegionStatus,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";

import { useWatchedDeployments } from "@/hooks/useDeploymentWatch";
import { useEnvironments } from "@/hooks/useEnvironment";
import { deploymentEndMs, deploymentImage, isInFlight, placementIn } from "@/lib/deployment-utils";
import { imageTag } from "@/lib/image";
import { environmentStatus } from "@/lib/resource-status";
import { maybeTsMs, tsMs } from "@/lib/time";

import { configuredRegions } from "@/lib/resource-regions";

import type { KeyedSource } from "./redeploy";

export const PAGE_SIZES = [10, 25, 50, 100];
export const DEFAULT_PAGE_SIZE = 10;

export const REFRESH_MS = 15_000;

export interface RegionView {
	name: string;
	status: RegionStatus | undefined;
	history: Deployment[];
	current: Deployment | undefined;
	/** The deployment whose ready replicas serve the region. */
	serving: Deployment | undefined;
	/** The deployment a rollback in this region returns to. */
	lastGood: Deployment | undefined;
}

export type ModalState =
	| { kind: "spec"; deploymentId: string; compareId: string | null; shown: Deployment[] }
	| {
			kind: "rollback";
			target: Deployment;
			current: Deployment | undefined;
			regions: string[];
			/** Sent by every confirm of this rollback, so a retry after a lost reply rolls back once. */
			idempotencyKey: string;
	  }
	| {
			kind: "redeploy";
			/** What the first confirm restarted, sent again by the next one; unset until then. */
			sources?: KeyedSource[];
	  }
	| { kind: "delete" };

export interface Notice {
	tone: "info" | "warn" | "bad";
	title: ReactNode;
	message: ReactNode;
}

/** The secrets the resource reads that changed after its oldest running replica started, by name. */
export function changedSecrets(
	secrets: readonly Secret[],
	resourceId: string,
	regions: readonly RegionView[],
): string[] {
	const starts = regions.flatMap((r) =>
		(r.status?.replicas ?? []).flatMap((replica) => {
			const ms = maybeTsMs(replica.startedAt);
			return ms === undefined || replica.state === "Stopping" || replica.state === "Stopped" ? [] : [ms];
		}),
	);
	if (starts.length === 0) return [];
	const oldest = Math.min(...starts);
	return secrets
		.filter((s) => s.usedBy.some((u) => u.resourceId === resourceId) && tsMs(s.updatedAt) > oldest)
		.map((s) => s.name)
		.toSorted();
}

export function depImage(dep: Deployment | undefined): string {
	return dep === undefined ? "" : deploymentImage(dep);
}

export function depTag(dep: Deployment | undefined): string {
	return imageTag(depImage(dep));
}

function byNewest(a: Deployment, b: Deployment): number {
	return tsMs(b.createdAt) - tsMs(a.createdAt);
}

export function buildRegions(
	resource: Resource,
	deployments: Deployment[],
	environmentId: string,
	environment: EnvironmentStatus | undefined,
	currentDeployments: Deployment[] = [],
): RegionView[] {
	const names = new Set<string>();
	for (const r of configuredRegions(resource, environmentId)) names.add(r);
	for (const r of environment?.regions ?? []) names.add(r.region);
	for (const d of deployments) {
		for (const p of d.placements) {
			if (p.region !== "") names.add(p.region);
		}
	}
	return [...names].map((name) => {
		const status = environment?.regions.find((r) => r.region === name);
		const history = deployments.filter((d) => placementIn(d, name) !== undefined).toSorted(byNewest);
		const byId = (id: string) => currentDeployments.find((d) => d.id === id) ?? history.find((d) => d.id === id);
		const currentId = status?.deploymentId;
		const current = currentId ? byId(currentId) : history.find((d) => placementIn(d, name)?.live);
		const servingId = status?.servingDeploymentId;
		const serving = servingId ? byId(servingId) : undefined;
		const lastGoodId = status?.lastGoodDeploymentId;
		const lastGood = lastGoodId ? byId(lastGoodId) : undefined;
		return { name, status, history, current, serving, lastGood };
	});
}

export interface RegionProblem {
	region: string;
	title: ReactNode;
	message: string;
	/** The problem's cause in plain words. */
	detail: string;
	facts: ProblemFacts | undefined;
}

export function regionProblem(region: RegionView): RegionProblem | undefined {
	const status = region.status;
	// A warning leaves the region serving, so it is no incident.
	if (status?.problemSeverity !== ProblemSeverity.ERROR) return undefined;
	const message = status.message ?? "";
	const { detail, facts } = status;
	switch (status.status) {
		case ResourceStatus.UNAVAILABLE:
			return { region: region.name, title: "Service unavailable", message, detail, facts };
		case ResourceStatus.DEGRADED:
			return { region: region.name, title: "Service degraded", message, detail, facts };
		case ResourceStatus.UNKNOWN:
			return { region: region.name, title: "Not reporting", message, detail, facts };
		case ResourceStatus.HEALTHY:
			break;
		case ResourceStatus.DEPLOYING:
			break;
		case ResourceStatus.PAUSED:
			break;
		case ResourceStatus.DELETING:
			break;
		case ResourceStatus.UNSPECIFIED:
			break;
	}
	return {
		region: region.name,
		title: withCode`Deployment ${formatShortId(status.deploymentId)} failed in ${region.name}`,
		message,
		detail,
		facts,
	};
}

export function isDeployed(region: RegionView): boolean {
	return placementIn(region.current, region.name)?.live === true;
}

export function canRollBackTo(dep: Deployment, region: RegionView): boolean {
	return dep.id !== region.current?.id && dep.status !== DeploymentStatus.FAILED && dep.spec !== undefined;
}

/** A deployment of the region the page has loaded. */
export function regionDeployment(region: RegionView, id: string | undefined): Deployment | undefined {
	if (id === undefined || id === "") return undefined;
	return [region.current, region.serving, region.lastGood, ...region.history].find((d) => d?.id === id);
}

/** The regions with a problem whose newest deployment is not still rolling out. */
export function problemRegions(regions: RegionView[]): RegionView[] {
	return regions.filter(
		(r) => (r.current === undefined || !isInFlight(r.current.status)) && regionProblem(r) !== undefined,
	);
}

// A healthy region without an earlier release must not hide the rollback a sibling region still offers.
export function focusRegion(regions: RegionView[]): RegionView | undefined {
	return problemRegions(regions)[0] ?? regions.find((r) => isDeployed(r) && r.lastGood !== undefined);
}

/** The deployment before dep in the region, by ID; empty for the region's first deployment. */
export function previousDeploymentId(dep: Deployment, region: string): string {
	return placementIn(dep, region)?.previousDeploymentId ?? "";
}

/** How long after a resource first starts its metrics take to show up. */
const METRICS_DELAY_MS = 2 * 60_000;

/** Whether no deployed region has a placement that started METRICS_DELAY_MS or more ago. */
export function metricsPending(deployed: readonly RegionView[], nowMs: number): boolean {
	return (
		deployed.length > 0 &&
		deployed.every((r) =>
			[r.current, ...r.history].every((d) => {
				const startedMs = maybeTsMs(placementIn(d, r.name)?.startedAt);
				return startedMs === undefined || nowMs - startedMs < METRICS_DELAY_MS;
			}),
		)
	);
}

/** Time from creation until the deployment turned ready, or until it ended or last changed once finished. */
export function tookMs(dep: Deployment): number | undefined {
	const created = maybeTsMs(dep.createdAt);
	const end = deploymentEndMs(dep);
	if (created === undefined || end === undefined) return undefined;
	return Math.max(0, end - created);
}

/** The newest page of the environment's deployments with their total, the history table's first page at its default size. */
export function deploymentsRequest(resourceId: string, environmentId: string | undefined) {
	if (resourceId === "" || environmentId === undefined) return skipToken;
	return {
		resourceId,
		environmentId,
		pageSize: DEFAULT_PAGE_SIZE,
		view: DeploymentListView.FULL,
		includeTotalCount: true,
	};
}

export function statusEnvironmentId(resource: Resource, requested: string | null): string | undefined {
	const statuses = resource.environmentStatuses;
	const match =
		requested === null
			? statuses[0]
			: statuses.find((e) => e.environmentSlug === requested || e.environmentId === requested);
	return match?.environmentId;
}

/** The deployments each region of the environment runs, is rolling out or last ran well. */
function regionDeploymentIds(resource: Resource, environmentId: string | undefined): string[] {
	const regions = environmentStatus(resource, environmentId)?.regions ?? [];
	return [
		...new Set(
			regions
				.flatMap((region) => [region.deploymentId, region.servingDeploymentId, region.lastGoodDeploymentId])
				.filter((id) => id !== ""),
		),
	];
}

/**
 * Fetches what the resource page first shows and the cache lacks, so opening it soon after shows it at once:
 * the resource, its deployments in the environment the address names, and each region's current deployments.
 */
export async function prefetchResource(
	queryClient: QueryClient,
	transport: Transport,
	{ resourceId, env }: { resourceId: string; env: string | null },
) {
	const cached = <T extends object>(options: T) => ({ ...options, staleTime: "static" as const });
	const { resource } = await queryClient.query(
		cached(createQueryOptions(getResource, { key: { case: "resourceId", value: resourceId } }, { transport })),
	);
	if (resource === undefined) return;
	const environmentId = statusEnvironmentId(resource, env);
	if (environmentId === undefined) return;
	await Promise.all([
		queryClient.query(
			cached(createQueryOptions(listDeployments, deploymentsRequest(resourceId, environmentId), { transport })),
		),
		...regionDeploymentIds(resource, environmentId).map(
			async (deploymentId) =>
				await queryClient.query(cached(createQueryOptions(getDeployment, { deploymentId }, { transport }))),
		),
	]);
}

/** A stream updates a deployment only once a read has cached it. */
function streamKeepsCurrent(streamOpen: boolean, cached: unknown) {
	return streamOpen && cached !== undefined;
}

export function useResourceData(resourceId: string) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const { active, requested, isLoading: environmentsLoading } = useEnvironments();
	const resourceQuery = useQuery(
		getResource,
		{ key: { case: "resourceId", value: resourceId } },
		{ enabled: resourceId !== "", refetchInterval: REFRESH_MS },
	);
	const resource = resourceQuery.data?.resource;
	const environmentId =
		active?.id ??
		(resource === undefined || environmentsLoading ? undefined : statusEnvironmentId(resource, requested));
	// The history table's first page shares this request, so it leaves the polling to this one.
	const deploymentsQuery = useQuery(listDeployments, deploymentsRequest(resourceId, environmentId), {
		refetchInterval: REFRESH_MS,
		staleTime: REFRESH_MS,
	});
	// What the page shows, held while the deployments a newer resource names load.
	const [held, setHeld] = useState<{ resourceId: string; environmentId: string | undefined; resource: Resource }>();
	const shown = held?.resourceId === resourceId && held.environmentId === environmentId ? held.resource : undefined;
	const currentIds = [
		...new Set([shown, resource].flatMap((r) => (r === undefined ? [] : regionDeploymentIds(r, environmentId)))),
	];
	const watched = useWatchedDeployments();
	const currentQueries = useQueries({
		queries: currentIds.map((deploymentId) => ({
			...createQueryOptions(getDeployment, { deploymentId }, { transport }),
			refetchInterval: (query: { state: { data: unknown } }) =>
				streamKeepsCurrent(watched.has(deploymentId), query.state.data) ? false : REFRESH_MS,
		})),
	});
	const error = useHeldReads([resourceQuery, deploymentsQuery, ...currentQueries]);
	const anyLoading =
		environmentsLoading || [resourceQuery, deploymentsQuery, ...currentQueries].some((query) => query.isLoading);
	const loaded = anyLoading ? undefined : resource;
	if (loaded !== undefined && loaded !== shown) setHeld({ resourceId, environmentId, resource: loaded });
	const nothingToShow = error === null && shown === undefined;
	// Ends once the page can show the deployments the refreshed resource names; a failed read shows through its query.
	const refresh = async () => {
		const [latest] = await Promise.all([
			resourceQuery.refetch(),
			deploymentsQuery.refetch(),
			...currentQueries.map(async (query) => await query.refetch()),
		]);
		const ids = latest.data?.resource === undefined ? [] : regionDeploymentIds(latest.data.resource, environmentId);
		await Promise.allSettled(
			ids.map(
				async (deploymentId) =>
					await queryClient.query({
						...createQueryOptions(getDeployment, { deploymentId }, { transport }),
						staleTime: "static",
					}),
			),
		);
	};
	return {
		resource: shown ?? resource,
		environmentId,
		deployments: deploymentsQuery.data?.deployments ?? [],
		currentDeployments: currentQueries.flatMap((query) =>
			query.data?.deployment === undefined ? [] : [query.data.deployment],
		),
		isLoading: anyLoading && nothingToShow,
		error,
		refresh,
	};
}

/** The deployments the spec dialog can pick, newest first: the ones it shows and each region's history. */
export function specChoices(
	shown: readonly Deployment[],
	currents: readonly Deployment[],
	regions: readonly RegionView[],
): Deployment[] {
	return [
		...new Map(
			[...shown, ...currents, ...regions.flatMap((r) => r.history)]
				.toSorted((a, b) => tsMs(b.createdAt) - tsMs(a.createdAt))
				.map((d) => [d.id, d]),
		).values(),
	];
}

/** The deployments that ran in all of `names` and can be rolled back to there. */
export function rollbackChoices(
	names: readonly string[],
	regions: readonly RegionView[],
	choices: readonly Deployment[],
): Deployment[] {
	const targets = regions.filter((r) => names.includes(r.name));
	return choices.filter(
		(d) => names.every((name) => placementIn(d, name) !== undefined) && targets.every((r) => canRollBackTo(d, r)),
	);
}
