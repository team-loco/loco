import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	createQueryOptions,
	useInfiniteQuery,
	useQuery as useConnectQuery,
	useTransport,
} from "@connectrpc/connect-query";
import { listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { type Deployment, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { getResource, listEnvironmentProblems } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { type Resource, type ResourceProblem } from "@gen/loco/resource/v1/resource_pb";
import type { Event } from "@gen/loco/event/v1/event_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { keepPreviousData, useQueries } from "@tanstack/react-query";
import { RotateCwIcon, ScrollTextIcon } from "lucide-react";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { parseAsString, useQueryState } from "nuqs";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { Link, useNavigate } from "react-router";
import { toast } from "@/lib/toast";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { ROLLOUT_STYLE, StatusBadge, type StatusStyle, resourceStatusStyle } from "@/components/design/StatusBadge";
import { NavArrow } from "@/components/design/NavArrow";
import { FactChips } from "@/components/design/FactChips";
import { problemFacts } from "@/lib/facts";
import { PlacementChips, RegionChip } from "@/components/design/PlacementChips";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { Values } from "@/components/design/Values";
import { useAuth } from "@/auth/AuthProvider";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { namedEvents, useWorkspaceEventPages } from "@/hooks/useWorkspaceEvents";
import { ACTIVITY_EVENT_TYPES } from "@/lib/runtime-events";
import {
	ACTIVITY_PAGE,
	type ActivityLevel,
	RECENT_MS,
	type StepState,
	activityDeployments,
	activityEvents,
	clockLabel,
	deployPhase,
	deploySteps,
	finishedFacts,
	reportedReadyLabel,
} from "@/lib/activity-deploys";
import { deploymentBuild, deploymentHeadline, deploymentProblem, isInFlight } from "@/lib/deployment-utils";
import { ACTIVITY_PARAM, buildLogsPath, observabilityPath, resourcePath } from "@/lib/routes";
import { refetchUnlessMissing, resourceMissing } from "@/lib/not-found";
import { problemRollout } from "@/lib/resource-status";
import { DAY_MS, formatRelative, maybeTsMs } from "@/lib/time";
import { cn } from "@/lib/utils";
import { asSeverity, eventItem } from "@/pages/observability/events";
import { EventBody } from "@/pages/observability/EventBody";
import { PROBLEM_REASONS, problemLogsHref } from "@/pages/resource/deployment-progress";

import { ActivityButton, ActivityCard, ActivityPanel, EventHeader, ShowMore, useActivityLevel } from "./ActivityShell";
import { type DeployToast, degradedToast, deployToasts } from "./deploy-toasts";
import { ActivityResourceFilter } from "./ActivityResourceFilter";
import { useDeployEvents } from "./useDeployEvents";

const EMPTY_RESOURCES: Resource[] = [];
const CLOCK_TICK_MS = 60_000;
const PROBLEMS_PAGE = 200;
const POLL_MS = 5000;
const IDLE_POLL_MS = 15_000;
const STEP_NAMES = { build: "Build image", deploy: "Deploy replicas" } as const;
const STEP_CLASS: Record<StepState, string> = {
	pending: "bg-line2",
	active: "dwa-active bg-info",
	retry: "dwa-active bg-info",
	done: "bg-fg3",
	skipped: "bg-line",
};
const TOAST_MS = 9000;
const LIVE_TOAST_MS = 5000;

function showDeployToast(t: DeployToast, onView: () => void) {
	const show = {
		deploying: toast,
		warning: toast.warning,
		failed: toast.error,
		live: toast.success,
	}[t.tone];
	// Each change replaces the deployment's toast, so every option is set, even when empty.
	show(t.title, {
		id: `deploy-${t.deploymentId}`,
		description: t.description,
		action: { label: "View", onClick: onView },
		icon: t.tone === "deploying" ? <RotateCwIcon className="size-4" /> : undefined,
		duration: t.tone === "failed" ? Infinity : t.tone === "live" ? LIVE_TOAST_MS : TOAST_MS,
	});
}

function CardName({
	name,
	href,
	note,
	onNavigate,
}: {
	name: string;
	href: string;
	note: string;
	onNavigate: () => void;
}) {
	return (
		<div className="flex min-w-0 items-baseline gap-2">
			<Link to={href} onClick={onNavigate} className="group/nav flex shrink-0 text-[15.5px] font-medium">
				{name}
				<NavArrow />
			</Link>
			{note !== "" && <span className="min-w-0 truncate text-[13px] text-fg3">{note}</span>}
		</div>
	);
}

function StatusLabel({ glyph, label }: StatusStyle) {
	return (
		<span className="inline-flex items-center gap-2">
			<StatusGlyph glyph={glyph} />
			{label}
		</span>
	);
}

function CardActions({
	name,
	resourceHref,
	logsHref,
	logsLabel = "Logs",
	onNavigate,
}: {
	name: string;
	resourceHref: string;
	logsHref: string;
	logsLabel?: string;
	onNavigate: () => void;
}) {
	return (
		<div className="mt-0.5 flex gap-1.5">
			{[
				{ to: resourceHref, label: `Open ${name}` },
				{ to: logsHref, label: logsLabel, icon: <ScrollTextIcon className="text-fg3" /> },
			].map((action) => (
				<Button
					key={action.label}
					variant="outline"
					nativeButton={false}
					render={<Link to={action.to} onClick={onNavigate} />}
					className="h-7 bg-background px-2.5 text-[12.5px]"
				>
					{action.icon}
					{action.label}
				</Button>
			))}
		</div>
	);
}

function AlertCard({
	problem,
	resourceHref,
	logsHref,
	nowMs,
	onNavigate,
}: {
	problem: ResourceProblem;
	resourceHref: string;
	logsHref: string;
	nowMs: number;
	onNavigate: () => void;
}) {
	const rollout = problemRollout(problem);
	const sinceMs = maybeTsMs(problem.since);
	const style = resourceStatusStyle(problem.status);
	return (
		<ActivityCard>
			<div className="flex items-center justify-between gap-2.5">
				<span className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[13px]">
					<StatusLabel {...style} />
					{rollout !== undefined && <StatusLabel {...ROLLOUT_STYLE[rollout]} />}
				</span>
				{sinceMs !== undefined && (
					<span className="font-mono text-[12px] text-fg3">
						started {formatRelative(sinceMs, nowMs, { past: true })}
					</span>
				)}
			</div>
			<CardName name={problem.name} href={resourceHref} note={problem.description} onNavigate={onNavigate} />
			<div className="flex">
				<RegionChip>{problem.region}</RegionChip>
			</div>
			{problem.message !== "" && (
				<p className="m-0 rounded-[6px] bg-background px-3 py-2.5 text-[12px] leading-[1.55] break-words text-foreground">
					{problem.message}
					{problem.detail !== "" && (
						<>
							{" "}
							<InlineCode>{problem.detail}</InlineCode>
						</>
					)}
				</p>
			)}
			<FactChips facts={problemFacts(problem.facts)} />
			<CardActions name={problem.name} resourceHref={resourceHref} logsHref={logsHref} onNavigate={onNavigate} />
		</ActivityCard>
	);
}

function EventCards({
	events,
	level,
	resourceHref,
	logsHref,
	nowMs,
	onNavigate,
}: {
	events: readonly Event[];
	level: ActivityLevel;
	resourceHref: (resourceId: string) => string;
	logsHref: (slug: string) => string;
	nowMs: number;
	onNavigate: () => void;
}) {
	return activityEvents(namedEvents(events).map(eventItem), level).map((e) => {
		return (
			<ActivityCard key={e.id}>
				<EventHeader type={e.type} severity={asSeverity(e.severity)} ts={e.ts} nowMs={nowMs} />
				<CardName name={e.resourceName} href={resourceHref(e.resourceId)} note={e.title} onNavigate={onNavigate} />
				<EventBody event={e} className="text-[12px] text-fg2" />
				<div className="mt-0.5 flex">
					<Button
						variant="outline"
						nativeButton={false}
						render={<Link to={logsHref(e.event.resourceSlug)} onClick={onNavigate} />}
						className="h-7 bg-background px-2.5 text-[12.5px]"
					>
						<ScrollTextIcon className="text-fg3" />
						Logs
					</Button>
				</div>
			</ActivityCard>
		);
	});
}

function DeployCard({
	deployment,
	ready,
	name,
	resourceHref,
	logsHref,
	buildLogsHref,
	onNavigate,
}: {
	deployment: Deployment;
	ready: ReadonlyMap<string, number>;
	name: string;
	resourceHref: string;
	logsHref: string;
	buildLogsHref: string | undefined;
	onNavigate: () => void;
}) {
	const running = isInFlight(deployment.status);
	const nowMs = useNow(running ? 1000 : CLOCK_TICK_MS).getTime();
	const phase = deployPhase(deployment);
	const problem = deploymentProblem(deployment);
	const reason = problem === undefined ? undefined : PROBLEM_REASONS[problem.reason];
	const steps = deploySteps(deployment);
	const created = maybeTsMs(deployment.createdAt) ?? nowMs;
	const buildLogs =
		buildLogsHref !== undefined &&
		(deployment.status === DeploymentStatus.BUILDING || problem?.reason === "build_failed");
	return (
		<ActivityCard>
			<div className="flex items-center justify-between gap-2.5">
				<StatusBadge {...phase} />
				{running ? (
					<span className="font-mono text-[12px] text-foreground" title="Time since the deployment was created">
						{clockLabel(nowMs - created)}
					</span>
				) : (
					<Values facts={finishedFacts(deployment, nowMs)} className="font-mono text-[12px] text-fg3" />
				)}
			</div>
			<CardName name={name} href={resourceHref} note={deploymentHeadline(deployment)} onNavigate={onNavigate} />
			<PlacementChips placements={deployment.placements} />
			{running ? (
				<div className="flex items-center gap-2.5 text-[13px]">
					<span aria-hidden className="flex shrink-0 gap-[3px]">
						{(["build", "deploy"] as const).map((step) => (
							<i key={step} className={cn("dwa-step h-1 w-3.5 rounded-[2px]", STEP_CLASS[steps[step]])} />
						))}
					</span>
					<span className="flex min-w-0 flex-col gap-px">
						<b className="font-medium">{STEP_NAMES[steps.current]}</b>
						{problem !== undefined && problem.message !== "" && (
							<span className="truncate font-mono text-[12px] text-fg3">{problem.message}</span>
						)}
					</span>
				</div>
			) : problem !== undefined && deployment.status !== DeploymentStatus.RUNNING ? (
				<div className="flex flex-col gap-px text-[13px]">
					<b className={cn("font-medium", deployment.status === DeploymentStatus.FAILED ? "text-err" : "text-warn")}>
						{reason ?? problem.message}
					</b>
					{reason !== undefined ? (
						<span className="text-fg2">{problem.message}</span>
					) : (
						problem.detail !== "" && <span className="text-fg2">{problem.detail}</span>
					)}
					<FactChips facts={problemFacts(problem.facts)} className="mt-1" />
				</div>
			) : (
				deployment.status !== DeploymentStatus.FAILED &&
				deployment.status !== DeploymentStatus.CANCELED && (
					<span className="text-[12.5px] text-fg2">{reportedReadyLabel(deployment, ready)}</span>
				)
			)}
			<CardActions
				name={name}
				resourceHref={resourceHref}
				logsHref={buildLogs ? buildLogsHref : (problemLogsHref(logsHref, deployment) ?? logsHref)}
				logsLabel={buildLogs ? "Build logs" : "Logs"}
				onNavigate={onNavigate}
			/>
		</ActivityCard>
	);
}

/** Whether a list's last load failed. A retry of a list with no data clears its error, so its load times decide while it runs. */
function lastLoadFailed(query: { isError: boolean; errorUpdatedAt: number; dataUpdatedAt: number }) {
	return query.isError || query.errorUpdatedAt > query.dataUpdatedAt;
}

/** The last error of each query, by key. A refetch of a query with no data clears its error while it runs. */
function useLastErrors(queries: readonly { key: string; error: unknown }[]): ReadonlyMap<string, unknown> {
	const [errors, setErrors] = useState<ReadonlyMap<string, unknown>>(() => new Map());
	const fresh = queries.filter(({ key, error }) => error !== null && errors.get(key) !== error);
	if (fresh.length > 0) setErrors(new Map([...errors, ...fresh.map(({ key, error }) => [key, error] as const)]));
	return errors;
}

export function AlertsDrawer({ environment: active }: { environment: Environment }) {
	const transport = useTransport();
	// The drawer is open while the page's address carries the activity parameter, whose value names the resource it shows.
	const [activity, setActivity] = useQueryState(ACTIVITY_PARAM, parseAsString);
	const open = activity !== null;
	const [level] = useActivityLevel();
	const [openedAtMs, setOpenedAtMs] = useState(0);
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const canReadWorkspace =
		activeOrgId !== null && activeWorkspaceId !== null && holds(activeOrgId, activeWorkspaceId, Scope.READ);
	const [shown, setShown] = useState(ACTIVITY_PAGE);
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	// When the drawer started watching this environment: the event stream starts here, deployments that last
	// changed before it toast only when they change again, and the closed drawer lists from 30 minutes before it.
	const [watchedSinceMs] = useState(Date.now);
	const navigate = useNavigate();
	const viewerId = useAuth().user?.id ?? "";
	const problemsRequest = { workspaceId: activeWorkspaceId ?? "", environmentId: active.id };
	const problemCount = useConnectQuery(
		listEnvironmentProblems,
		{ ...problemsRequest, pageSize: 1 },
		{ enabled: activeWorkspaceId !== null, refetchInterval: IDLE_POLL_MS },
	);
	// While the drawer is open it shows these changes, so no toasts show.
	const show = (toasts: readonly DeployToast[]) => {
		if (open || activeOrgId === null || activeWorkspaceId === null) return;
		for (const t of toasts)
			showDeployToast(t, () => {
				void navigate(resourcePath(activeOrgId, activeWorkspaceId, t.resourceId));
			});
	};
	const showDeploymentToasts = useEffectEvent(show);
	const heard = useDeployEvents(activeOrgId, activeWorkspaceId, active.id, (events) => {
		show(events.flatMap((event) => degradedToast(event) ?? []));
	});
	const openedTickMs = Math.floor((openedAtMs || watchedSinceMs) / CLOCK_TICK_MS) * CLOCK_TICK_MS;
	const sinceMs = openedTickMs - RECENT_MS;
	// The day before the drawer opened, rounded to the clock tick so the query key is stable.
	const eventsSinceMs = openedTickMs - DAY_MS;
	const deploymentsQuery = useConnectQuery(
		listDeployments,
		{
			workspaceId: activeWorkspaceId ?? "",
			environmentId: active.id,
			startTime: timestampFromMs(sinceMs),
			pageSize: 50,
		},
		{
			// Closed, the drawer reads deployments only after a deployment event, and polls only while one is in flight.
			enabled: (open || heard) && activeWorkspaceId !== null,
			placeholderData: keepPreviousData,
			refetchInterval: (q) =>
				(q.state.data?.deployments ?? []).some((d) => isInFlight(d.status)) ? POLL_MS : open ? IDLE_POLL_MS : false,
		},
	);

	const toastResourceIds = [
		...new Set((deploymentsQuery.data?.deployments ?? []).map((deployment) => deployment.resourceId)),
	];
	const {
		resources: toastResources,
		failed: failedResources,
		loading: resourcesLoading,
	} = useQueries({
		combine: (results) => ({
			resources: results.flatMap((query) => query.data?.resource ?? []),
			failed: results.flatMap((query, i) =>
				lastLoadFailed(query) ? [{ key: toastResourceIds[i] ?? "", error: query.error, refetch: query.refetch }] : [],
			),
			loading: results.some((query) => query.isLoading),
		}),
		queries: toastResourceIds.map((resourceId) => ({
			...createQueryOptions(getResource, { key: { case: "resourceId", value: resourceId } }, { transport }),
			refetchOnWindowFocus: refetchUnlessMissing(canReadWorkspace),
		})),
	});
	const scoped = activity !== null && activity !== "";
	const named = useConnectQuery(
		getResource,
		{ key: { case: "slugKey", value: { workspaceId: activeWorkspaceId ?? "", slug: activity ?? "" } } },
		{ enabled: scoped && activeWorkspaceId !== null, refetchOnWindowFocus: refetchUnlessMissing(canReadWorkspace) },
	);
	const shownResource = scoped && named.data?.resource?.slug === activity ? named.data.resource : undefined;
	// Until the chosen resource is known, the lists cannot be narrowed to it, so none of them shows.
	const unresolved = scoped && shownResource === undefined;
	const lastErrors = useLastErrors([{ key: `slug:${activity ?? ""}`, error: named.error }, ...failedResources]);
	const isMissing = (key: string) => resourceMissing(lastErrors.get(key), canReadWorkspace);
	const drawerResources = open
		? [
				...new Map(
					[...(shownResource === undefined ? [] : [shownResource]), ...toastResources].map((r) => [r.id, r]),
				).values(),
			]
		: EMPTY_RESOURCES;
	const problemPages = useInfiniteQuery(
		listEnvironmentProblems,
		{
			...problemsRequest,
			resourceId: shownResource?.id ?? "",
			pageSize: PROBLEMS_PAGE,
			pageToken: "",
		},
		{
			enabled: open && activeWorkspaceId !== null && !unresolved,
			refetchInterval: IDLE_POLL_MS,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);

	const recentEvents = useWorkspaceEventPages(
		activeWorkspaceId ?? "",
		{
			types: ACTIVITY_EVENT_TYPES,
			...(shownResource === undefined ? {} : { resourceIds: [shownResource.id] }),
			startMs: eventsSinceMs,
		},
		open && !unresolved,
	);

	const seenRef = useRef(new Map<string, string>());
	const fresh = deploymentsQuery.isPlaceholderData ? undefined : deploymentsQuery.data?.deployments;
	// Sonner is outside React, so each new page of deployments syncs into it here.
	useEffect(() => {
		if (fresh === undefined) return;
		const names = new Map(toastResources.map((r) => [r.id, r.name]));
		const { seen, toasts } = deployToasts(seenRef.current, fresh, names, viewerId, watchedSinceMs);
		seenRef.current = seen;
		showDeploymentToasts(toasts);
	}, [fresh, toastResources, watchedSinceMs, viewerId]);

	const { hasNextPage, isFetchingNextPage, fetchNextPage } = problemPages;

	if (activeOrgId === null || activeWorkspaceId === null) return null;

	const byId = new Map(drawerResources.map((r) => [r.id, r]));
	// Placeholder rows from an earlier opening can belong to another environment.
	const deployments = activityDeployments(deploymentsQuery.data?.deployments ?? [], nowMs).filter(
		(d) => byId.has(d.resourceId) && d.environmentId === active.id,
	);
	const ready = new Map<string, number>();
	for (const region of drawerResources.flatMap((r) => r.environmentStatuses.flatMap((e) => e.regions))) {
		ready.set(region.servingDeploymentId, (ready.get(region.servingDeploymentId) ?? 0) + region.readyReplicas);
	}
	// A page fetched after the list changed can repeat a row an earlier page held.
	const shownProblems = [
		...new Map(
			(problemPages.data?.pages ?? []).flatMap((page) => page.problems).map((p) => [`${p.resourceId}/${p.region}`, p]),
		).values(),
	];
	// A card needs its resource, so a resource that failed to load hides its deployments. A deleted one has none to miss.
	const failedDeployments = [
		...(lastLoadFailed(deploymentsQuery) ? [deploymentsQuery] : []),
		...(scoped ? [] : failedResources.filter(({ key }) => !isMissing(key))),
	];
	const failedLists = [
		{ name: "this resource", failed: lastLoadFailed(named), error: named.error, retry: named.refetch },
		{
			name: "problems",
			failed: lastLoadFailed(problemPages),
			error: problemPages.error,
			retry: problemPages.isFetchNextPageError ? fetchNextPage : problemPages.refetch,
		},
		{
			name: "deployments",
			failed: failedDeployments.length > 0,
			error: failedDeployments.find((query) => query.error !== null)?.error ?? null,
			retry: async () => await Promise.all(failedDeployments.map(async (query) => await query.refetch())),
		},
		{
			name: "events",
			failed: lastLoadFailed(recentEvents.query),
			error: recentEvents.query.error,
			retry: recentEvents.query.refetch,
		},
	].filter((list) => list.failed);
	const count = problemCount.data?.resourceCount ?? 0;
	const matches = (resourceId: string) => shownResource === undefined || shownResource.id === resourceId;
	const levelMatches = (d: Deployment) => level === "all" || ["warn", "err"].includes(deployPhase(d).glyph);
	const shownDeployments = deployments.filter((d) => matches(d.resourceId) && levelMatches(d));
	const finishedShown = shownDeployments.filter((d) => !isInFlight(d.status));
	const envParams = { env: active.slug };
	const openChange = (next: boolean) => {
		if (next) setOpenedAtMs(Date.now());
		void setActivity(next ? "" : null);
	};
	const pickResource = (slug: string) => {
		void setActivity(slug, { history: "replace" });
	};
	const close = () => {
		openChange(false);
	};
	const deploymentBuildLogsHref = (deployment: Deployment) => {
		const buildId = deploymentBuild(deployment)?.buildId ?? "";
		if (buildId === "") return undefined;
		return buildLogsPath(activeOrgId, activeWorkspaceId, buildId, {
			createdAt: deployment.createdAt,
			finishedAt: deployment.completedAt,
		});
	};
	const deployCard = (d: Deployment) => {
		const resource = byId.get(d.resourceId);
		return (
			<DeployCard
				key={d.id}
				deployment={d}
				ready={ready}
				name={resource?.name ?? ""}
				resourceHref={resourcePath(activeOrgId, activeWorkspaceId, d.resourceId)}
				logsHref={observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
					...envParams,
					r: [resource?.slug ?? ""],
				})}
				buildLogsHref={deploymentBuildLogsHref(d)}
				onNavigate={close}
			/>
		);
	};

	return (
		<>
			<ActivityButton
				label="Workspace activity"
				count={count}
				open={open}
				onOpen={() => {
					openChange(true);
				}}
			/>
			<ActivityPanel
				open={open}
				onOpenChange={openChange}
				title={scoped ? withCode`${shownResource?.name ?? activity} activity` : "Workspace activity"}
				closeLabel="Close workspace activity"
				loading={
					unresolved ||
					resourcesLoading ||
					[problemPages, deploymentsQuery, recentEvents.query].some(
						(query) => query.isLoading || query.isPlaceholderData,
					)
				}
				filter={
					<ActivityResourceFilter
						workspaceId={activeWorkspaceId}
						slug={activity ?? ""}
						selected={shownResource}
						onChange={pickResource}
					/>
				}
			>
				{unresolved ? (
					lastLoadFailed(named) && (
						<li>
							{isMissing(`slug:${activity}`) ? (
								<EmptyState title="Resource not found">It may have been deleted.</EmptyState>
							) : (
								<PartialError
									title="Couldn’t load this resource"
									detail="Its activity can’t be shown."
									error={named.error}
									onRetry={named.refetch}
								/>
							)}
						</li>
					)
				) : (
					<>
						{failedLists.length > 0 && (
							<li>
								<PartialError
									title={`Couldn’t load ${new Intl.ListFormat("en").format(failedLists.map((list) => list.name))}`}
									detail="Some activity is missing or out of date."
									error={failedLists.find((list) => list.error !== null)?.error}
									onRetry={async () => await Promise.all(failedLists.map(async (list) => await list.retry()))}
								/>
							</li>
						)}
						{shownDeployments.filter((d) => isInFlight(d.status)).map(deployCard)}
						{shownProblems.map((p) => (
							<AlertCard
								key={`${p.resourceId}/${p.region}`}
								problem={p}
								resourceHref={resourcePath(activeOrgId, activeWorkspaceId, p.resourceId)}
								logsHref={observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
									...envParams,
									r: [p.slug],
								})}
								nowMs={nowMs}
								onNavigate={close}
							/>
						))}
						{hasNextPage && (
							<ShowMore
								disabled={isFetchingNextPage}
								onClick={() => {
									void fetchNextPage();
								}}
							>
								Show more problems
							</ShowMore>
						)}
						<EventCards
							// While the events of a newly chosen resource load, the list still holds the earlier choice.
							events={recentEvents.events.filter((event) => matches(event.resourceId))}
							level={level}
							resourceHref={(id) => resourcePath(activeOrgId, activeWorkspaceId, id)}
							logsHref={(slug) =>
								observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
									...envParams,
									r: [slug],
								})
							}
							nowMs={nowMs}
							onNavigate={close}
						/>
						{finishedShown.slice(0, shown).map(deployCard)}
						{finishedShown.length > shown && (
							<ShowMore
								onClick={() => {
									setShown(shown + ACTIVITY_PAGE);
								}}
							>
								Show {Math.min(ACTIVITY_PAGE, finishedShown.length - shown)} more
							</ShowMore>
						)}
					</>
				)}
			</ActivityPanel>
		</>
	);
}
