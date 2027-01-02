import { aroundWindow, windowValues } from "@/lib/obs-time";
import type { Build } from "@gen/loco/build/v1/build_pb";
import { formatShortId } from "@/lib/utils";
import { useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import { keepPreviousData, useQuery as useTanstackQuery, useQueryClient } from "@tanstack/react-query";
import { BellIcon, FileCodeIcon, RotateCwIcon, ScrollTextIcon, Settings2Icon, Undo2Icon } from "lucide-react";
import { useEffect, useState } from "react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useNavigate, useParams, useSearchParams } from "react-router";
import { toast } from "@/lib/toast";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { DeploymentTrigger, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import {
	deleteResource,
	getResource,
	listWorkspaceResources,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { listSecrets } from "@gen/loco/secret/v1/secret-SecretService_connectquery";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { BucketPage } from "@/pages/bucket/BucketPage";
import { VolumePage } from "@/pages/volume/VolumePage";
import { JobPage } from "@/pages/job/JobPage";

import { DeleteResourceDialog } from "@/components/DeleteResourceDialog";
import { useHeldRead } from "@/hooks/useHeldError";
import { InlineCode, InlineCodeList, withCode } from "@/components/design/InlineCode";
import { PageCommands, type PageCommand } from "@/components/shell/CommandMenu";
import { Dialog } from "@/components/design/Dialog";
import { NotDeployedYet } from "@/pages/resource/NotDeployedYet";
import { ErrorState } from "@/components/design/ErrorState";
import { Page, Section } from "@/components/design/Page";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { runtimeEventsOptions } from "@/hooks/runtime-events";
import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";
import { deploymentRegions } from "@/lib/deployment-utils";
import { toastConnectError } from "@/lib/error-handler";
import { notFound, resourceMissing } from "@/lib/not-found";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { environmentStatus } from "@/lib/resource-status";
import { replicaOf, resourceWorkload } from "@/lib/replica";
import { activitySearch, buildLogsPath, observabilityPath, resourcesPath, withEnv } from "@/lib/routes";
import { runtimeEvent } from "@/lib/runtime-events";
import { NoticeBanner, SecretsChangedNotice } from "@/pages/resource/Banners";
import { DeploymentsSection } from "@/pages/resource/DeploymentsSection";
import { NotInEnvironment } from "@/pages/resource/NotInEnvironment";
import {
	createDeployments,
	currentSources,
	toastRedeploying,
	withKeys,
	type KeyedSource,
} from "@/pages/resource/redeploy";
import { RedeployDialogContent, RollbackDialogContent } from "@/pages/resource/Dialogs";
import { WARNING_WINDOW_MS, newestFirst, recentWarningCount } from "@/pages/resource/events";
import { IncidentCard } from "@/pages/resource/IncidentCard";
import { METRIC_RANGES } from "@/pages/resource/metric";
import {
	buildRegions,
	changedSecrets,
	rollbackChoices,
	specChoices,
	depTag,
	focusRegion,
	isDeployed,
	metricsPending,
	useResourceData,
	type ModalState,
	type RegionProblem,
	type RegionView,
	type Notice,
} from "@/pages/resource/model";
import { MetricsPanel } from "@/pages/resource/MetricsPanel";
import { VolumeLine } from "@/pages/volume/VolumeLine";
import { ResourceHeader } from "@/pages/resource/ResourceHeader";
import { ResourceSkeleton } from "@/pages/resource/ResourceSkeleton";
import { ConnectSection } from "@/pages/resource/ConnectSection";
import { DeploymentProgress } from "@/pages/resource/DeploymentProgress";
import { queryStr, quoteValue } from "@/pages/observability/query";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { baseline, changedFields, savableDraft, type SettingsDraft } from "@/pages/resource/settings-draft";
import { SETTINGS_FOCUSES, SettingsView } from "@/pages/resource/SettingsView";
import { SettingsSaveErrorsContext } from "@/pages/resource/SettingsSections";
import { useSaveSettings } from "@/pages/resource/useSaveSettings";
import { SpecDialogContent } from "@/pages/resource/SpecDialog";

const EVENTS_REFRESH_MS = 30_000;
const CLOCK_TICK_MS = 60_000;

const VIEWS = ["overview", ...SETTINGS_FOCUSES] as const;
type View = (typeof VIEWS)[number];

const RESOURCE_PARAMS = {
	tab: parseAsStringLiteral(VIEWS).withDefault("overview"),
	env: parseAsString,
	range: parseAsStringLiteral(METRIC_RANGES).withDefault("1h"),
};

export function Resource() {
	const { resourceId = "" } = useParams<{ resourceId: string }>();
	const { active } = useEnvironments();
	// The page starts over when the user switches environment, not when the first one loads.
	const [shown, setShown] = useState({ environmentId: active?.id, switches: 0 });
	if (active !== undefined && active.id !== shown.environmentId) {
		setShown({
			environmentId: active.id,
			switches: shown.environmentId === undefined ? shown.switches : shown.switches + 1,
		});
	}
	return <ResourcePage key={`${resourceId}:${shown.switches}`} resourceId={resourceId} />;
}

function ResourcePage({ resourceId }: { resourceId: string }) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const navigate = useNavigate();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [{ tab: view, env, range }, setParams] = useQueryStates(RESOURCE_PARAMS, {
		history: "replace",
	});
	const {
		resource: loaded,
		environmentId,
		deployments,
		currentDeployments,
		isLoading,
		error,
		refresh,
	} = useResourceData(resourceId);
	const { holds } = useMyScopes();
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const configQuery = useQuery(getConfig, {});
	const configError = useHeldRead(configQuery);
	const eventScope = {
		orgId: activeOrgId ?? "",
		workspaceId: activeWorkspaceId ?? "",
		resourceId,
		environmentId: environmentId ?? "",
	};
	// The header counts the last hour's warnings; the start is rounded to the clock tick so the query key holds for a minute.
	const eventsFromMs = Math.floor(nowMs / CLOCK_TICK_MS) * CLOCK_TICK_MS - WARNING_WINDOW_MS;
	const eventsQuery = useTanstackQuery({
		...runtimeEventsOptions(transport, eventScope, { startMs: eventsFromMs }),
		placeholderData: keepPreviousData,
		refetchInterval: EVENTS_REFRESH_MS,
	});

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const canListResources = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.READ);
	// A failed load keeps the header from the workspace's list entry for this resource.
	const needsHeaderFallback = error !== null && loaded === undefined;
	const listedResource = useQuery(
		listWorkspaceResources,
		{ workspaceId: activeWorkspaceId ?? "", resourceIds: [resourceId] },
		{ enabled: canListResources && needsHeaderFallback },
	);

	const secretsQuery = useQuery(
		listSecrets,
		{ environmentId: environmentId ?? "" },
		{ enabled: environmentId !== undefined && canListResources },
	);

	const [modal, setModal] = useState<ModalState | null>(null);
	const [notice, setNotice] = useState<Notice | null>(null);
	const [redeploying, setRedeploying] = useState(false);
	const [draft, setDraft] = useState<SettingsDraft>({});
	// The page owns the save with the draft, so leaving the settings tab keeps the lock.
	const {
		save: saveSettings,
		saving,
		saveErrors,
		refusedFolder,
		leftover,
		clearSaveErrors,
	} = useSaveSettings(async (next, saved) => {
		setNotice(saved);
		await refresh();
		setDraft(next);
	});
	const deploy = useMutation(createDeployment);
	const del = useMutation(deleteResource, {
		onSuccess: async () => {
			if (resource === undefined) throw new Error("Cannot delete an unloaded resource");
			await invalidateWorkspaceResources(queryClient, transport, resource.workspaceId);
		},
	});

	// An image typed before a repository was connected is not an unsaved change.
	const sourceQuery = useQuery(
		getSource,
		{ resourceId, environmentId: environmentId ?? "" },
		{ enabled: draft.image !== undefined && environmentId !== undefined },
	);

	const [search] = useSearchParams();
	const rawTab = search.get("tab");
	const rawRange = search.get("range");
	const badTab = rawTab !== null && !(VIEWS as readonly string[]).includes(rawTab);
	// A bucket's usage ranges differ from these, so its page keeps its own.
	const usesMetricRanges =
		loaded !== undefined && loaded.type !== ResourceType.BUCKET && loaded.type !== ResourceType.VOLUME;
	const badRange = usesMetricRanges && rawRange !== null && !(METRIC_RANGES as readonly string[]).includes(rawRange);
	useEffect(() => {
		if (badTab || badRange)
			void setParams({ ...(badTab && { tab: "overview" }), ...(badRange && { range: "1h" }) } as const, {
				history: "replace",
			});
	}, [badTab, badRange, setParams]);

	const setView = (next: View) => {
		void setParams({ tab: next }, { history: "push" });
	};

	if (isLoading) return <ResourceSkeleton />;
	if (loaded?.type === ResourceType.JOB)
		return (
			<JobPage
				resource={loaded}
				environmentId={environmentId}
				deployments={deployments}
				currentDeployments={currentDeployments}
				refresh={refresh}
			/>
		);
	if (loaded?.type === ResourceType.BUCKET)
		return <BucketPage resource={loaded} environmentId={environmentId} refresh={refresh} />;
	if (loaded?.type === ResourceType.VOLUME)
		return <VolumePage resource={loaded} environmentId={environmentId} refresh={refresh} />;
	if (configQuery.isPending && configError === null) return <ResourceSkeleton />;
	if (configError !== null)
		return (
			<Page>
				<ErrorState error={configError} what="service defaults" rpc={getConfig} onRetry={configQuery.refetch} />
			</Page>
		);
	const defaults = configQuery.data?.serviceDefaults;
	if (defaults === undefined) return <ResourceSkeleton />;

	if (error !== null && resourceMissing(error, canListResources)) notFound();
	const resource = loaded ?? listedResource.data?.resources[0];
	if (resource === undefined) {
		if (error === null) notFound();
		return (
			<Page>
				<ErrorState error={error} what="this resource" rpc={getResource} onRetry={refresh} />
			</Page>
		);
	}

	const environment = environmentStatus(resource, environmentId);
	const configuration = resourceConfiguration(resource, environmentId ?? "");
	const notInEnvironment = environmentId !== undefined && configuration === undefined;
	// The environment whose outputs say how to connect to this service.
	const connects = canListResources && resource.type === ResourceType.SERVICE;
	const connectEnvironmentId = connects ? environmentId : undefined;
	const domains = resource.domains.filter((domain) => domain.environmentId === environmentId);
	const regions = buildRegions(resource, deployments, environmentId ?? "", environment, currentDeployments);
	const deployed = regions.filter(isDeployed);
	const noMetricsYet = metricsPending(deployed, nowMs);
	const redeploySources = currentSources(regions);
	const currents = redeploySources.map((s) => s.deployment);
	const events = newestFirst((eventsQuery.data?.events ?? []).map(runtimeEvent));
	const storedService = configuration?.spec?.spec.case === "service" ? configuration.spec.spec.value : undefined;
	const base = baseline(
		resource.slug,
		resource.name,
		resource.description ?? "",
		regions,
		configuredRegions(resource, environmentId ?? ""),
		domains.length > 0,
		defaults,
		configuration?.failurePolicy,
		storedService,
		configuration?.run,
	);
	const canWrite = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.WRITE, resourceId);
	const canDelete = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.ADMIN, resourceId);
	const staleSecrets = changedSecrets(secretsQuery.data?.secrets ?? [], resourceId, regions);
	const secretsNotice = (id: string) => (
		<SecretsChangedNotice
			id={id}
			names={staleSecrets}
			canWrite={canWrite}
			onRestart={() => {
				setModal({ kind: "redeploy" });
			}}
		/>
	);

	const envParam: Record<string, string> = env !== null ? { env } : {};
	const buildLogsHref = (buildId: string, build?: Build) =>
		hasWs ? buildLogsPath(activeOrgId, activeWorkspaceId, buildId, build) : undefined;
	const obsLink = (
		obsView: "logs" | "metrics" | "traces",
		filter: { key: string; value: string } | null = null,
	): string | undefined =>
		hasWs
			? observabilityPath(activeOrgId, activeWorkspaceId, obsView, {
					...envParam,
					r: [resource.slug],
					q: filter === null ? null : queryStr([{ key: filter.key, value: quoteValue(filter.value), neg: false }], ""),
				})
			: undefined;

	const focus = focusRegion(regions);
	const rollbackTarget = focus?.lastGood;
	const specDeployments = specChoices(modal?.kind === "spec" ? modal.shown : [], currents, regions);
	const rollbackOptions = (names: string[]) => rollbackChoices(names, regions, specDeployments);

	const redeployFrom = async (sources: KeyedSource[], trigger: DeploymentTrigger) => {
		setNotice(null);
		const failures = await createDeployments(deploy.mutateAsync, resourceId, sources, trigger);
		void refresh();
		return failures;
	};

	const handleRedeploy = async (sources: KeyedSource[]) => {
		setModal({ kind: "redeploy", sources });
		setRedeploying(true);
		const failures = await redeployFrom(sources, DeploymentTrigger.REDEPLOY);
		setRedeploying(false);
		if (failures.length > 0) {
			setNotice({
				tone: "bad",
				title: (
					<>
						Redeploying <InlineCode>{resource.name}</InlineCode> failed
					</>
				),
				message: failures.join("\n"),
			});
			return failures.join("\n");
		}
		setModal(null);
		toastRedeploying(resource.name, sources);
		return null;
	};

	const handleRollback = async (target: Deployment, names: string[], idempotencyKey: string) => {
		if (!canWrite) return null;
		const failures = await redeployFrom(
			[{ deployment: target, regions: names, idempotencyKey }],
			DeploymentTrigger.ROLLBACK,
		);
		if (failures.length > 0) {
			setNotice({
				tone: "bad",
				title: (
					<>
						Rolling back <InlineCode>{resource.name}</InlineCode> failed
					</>
				),
				message: failures.join("\n"),
			});
			return failures.join("\n");
		}
		setModal(null);
		toast.info(
			<>
				Rolling back <InlineCode>{resource.name}</InlineCode> in <InlineCodeList names={names} />
			</>,
			{
				description: withCode`New deployment created from ${formatShortId(target.id)} (${depTag(target)}). Replicas are being replaced.`,
			},
		);
		return null;
	};

	const handleDelete = async () => {
		try {
			await del.mutateAsync({ resourceId });
			toast.success(withCode`Deleted ${resource.name}`);
			setModal(null);
			if (hasWs) {
				void navigate(withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env));
			}
		} catch (err) {
			toastConnectError(err, "Failed to delete resource");
		}
	};

	const openRollback = (
		target: Deployment,
		current: Deployment | undefined,
		names: string[] = deploymentRegions(target),
	) => {
		if (!canWrite) return;
		setModal({ kind: "rollback", target, current, regions: names, idempotencyKey: crypto.randomUUID() });
	};
	const openSpec = (dep: Deployment | undefined, shown: Deployment[] = []) => {
		if (dep !== undefined) setModal({ kind: "spec", deploymentId: dep.id, compareId: null, shown: [dep, ...shown] });
	};
	const compareSpecs = (from: Deployment, to: Deployment) => {
		setModal({ kind: "spec", deploymentId: from.id, compareId: to.id, shown: [from, to] });
	};
	const openEvents = () => {
		void navigate({ search: activitySearch(search, resource.slug) });
	};
	const logsHref = obsLink("logs");
	const spec = deployed[0]?.current;
	const canRedeploy = canWrite && deployed.length > 0 && !redeploying;
	const askRedeploy = () => {
		setModal({ kind: "redeploy" });
	};
	const askRollback = () => {
		if (rollbackTarget !== undefined) openRollback(rollbackTarget, focus?.current);
	};
	const pageCommands: PageCommand[] = [];
	if (canRedeploy)
		pageCommands.push({
			id: "redeploy",
			label: `Restart ${resource.name}`,
			icon: <RotateCwIcon />,
			run: askRedeploy,
		});
	if (canWrite && rollbackTarget !== undefined)
		pageCommands.push({
			id: "rollback",
			label: `Roll back ${resource.name}`,
			icon: <Undo2Icon />,
			run: askRollback,
		});
	if (spec !== undefined)
		pageCommands.push({
			id: "view-spec",
			label: "View spec",
			meta: resource.name,
			icon: <FileCodeIcon />,
			run: () => {
				openSpec(spec);
			},
		});
	pageCommands.push(
		{
			id: "events",
			label: "Open events",
			keywords: "warnings activity",
			meta: resource.name,
			icon: <BellIcon />,
			run: openEvents,
		},
		{
			id: "settings",
			label: "Settings",
			keywords: "variables env scaling",
			meta: resource.name,
			icon: <Settings2Icon />,
			run: () => {
				setView("settings");
			},
		},
	);
	if (logsHref !== undefined)
		pageCommands.push({
			id: "logs",
			label: `Logs for ${resource.name}`,
			icon: <ScrollTextIcon />,
			run: () => {
				void navigate(logsHref);
			},
		});

	const problemCard = (region: RegionView, problem: RegionProblem) =>
		environmentId === undefined ? undefined : (
			<IncidentCard
				nowMs={nowMs}
				problem={problem}
				region={region}
				lastGood={region.lastGood}
				workspaceId={resource.workspaceId}
				environmentId={environmentId}
				resourceId={resource.id}
				logsHref={(query, at) =>
					hasWs
						? observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
								...envParam,
								r: [resource.slug],
								q: query,
								...(at === undefined ? {} : { ...windowValues(aroundWindow(at, nowMs)), at }),
							})
						: undefined
				}
				canWrite={canWrite}
				onRollback={openRollback}
			/>
		);

	return (
		<Page className="gap-5">
			<PageCommands items={pageCommands} />
			<LeaveGuard
				dirty={!del.isPending && changedFields(savableDraft(draft, sourceQuery.data?.source), base).size > 0}
				what={
					<>
						the settings of <InlineCode>{resource.name}</InlineCode>
					</>
				}
			/>
			<ResourceHeader
				environmentId={environmentId ?? ""}
				resource={resource}
				telemetry={{ logs: obsLink("logs"), metrics: obsLink("metrics"), traces: obsLink("traces") }}
				environment={environment}
				regions={regions}
				warnings={recentWarningCount(events, nowMs)}
				isSettings={view !== "overview"}
				configured={!notInEnvironment}
				canRedeploy={canRedeploy}
				canWrite={canWrite}
				canDelete={canDelete}
				rollbackTarget={rollbackTarget}
				onEvents={openEvents}
				onSettings={() => {
					setView(view === "overview" ? "settings" : "overview");
				}}
				onRedeploy={askRedeploy}
				onRollback={askRollback}
				onScale={() => {
					setView("scaling");
				}}
				onViewSpec={() => {
					openSpec(deployed[0]?.current);
				}}
				onDelete={() => {
					setModal({ kind: "delete" });
				}}
			/>
			{notice !== null && (
				<NoticeBanner
					notice={notice}
					onDismiss={() => {
						setNotice(null);
					}}
				/>
			)}

			{error !== null ? (
				<ErrorState error={error} what="this resource" rpc={getResource} onRetry={refresh} />
			) : notInEnvironment ? (
				<NotInEnvironment resource={resource} environmentId={environmentId} onAdded={refresh} />
			) : view === "overview" ? (
				<div className="flex flex-col gap-5">
					{secretsNotice("secrets-notice-ov")}
					<DeploymentProgress
						workspaceId={resource.workspaceId}
						problemCard={problemCard}
						regions={regions}
						logsHref={obsLink("logs")}
						regionLogsHref={(region) => obsLink("logs", { key: "region", value: region })}
						buildLogsHref={buildLogsHref}
						canWrite={canWrite}
						onCompare={compareSpecs}
						onRollback={openRollback}
					/>
					{connectEnvironmentId !== undefined && (
						<ConnectSection resourceId={resource.id} environmentId={connectEnvironmentId} />
					)}
					{deployed.length > 0 && environmentId !== undefined ? (
						<MetricsPanel
							nowMs={nowMs}
							pendingName={noMetricsYet ? resource.name : undefined}
							workspaceId={resource.workspaceId}
							environmentId={environmentId}
							resourceId={resource.id}
							regions={regions}
							range={range}
							onRange={(next) => {
								void setParams({ range: next });
							}}
							replicaLogsHref={(pod) =>
								obsLink("logs", { key: "replica", value: replicaOf(pod, resourceWorkload(resource.id)) })
							}
						/>
					) : (
						<Section>
							<NotDeployedYet
								name={resource.name}
								workspaceId={resource.workspaceId}
								resourceId={resource.id}
								environmentId={environmentId}
								stored={configuration?.run?.build}
								deployments={deployments}
								buildLogsHref={buildLogsHref}
								canWrite={canWrite}
							/>
						</Section>
					)}
					{environmentId !== undefined && (
						<VolumeLine resource={resource} environmentId={environmentId} envName={env} />
					)}
					<DeploymentsSection
						sourceConfigured={configuration !== undefined}
						resourceName={resource.name}
						environmentId={environmentId}
						nowMs={nowMs}
						resourceId={resource.id}
						workspaceId={resource.workspaceId}
						regions={regions}
						buildLogsHref={buildLogsHref}
						canWrite={canWrite}
						onRollback={openRollback}
						onViewSpec={openSpec}
						onCompareSpec={compareSpecs}
					/>
				</div>
			) : (
				<SettingsSaveErrorsContext value={saveErrors}>
					<SettingsView
						resource={resource}
						secretsNotice={secretsNotice("secrets-notice-set")}
						environmentId={environmentId ?? ""}
						regions={regions}
						draft={draft}
						base={base}
						focus={view}
						canWrite={canWrite}
						canDelete={canDelete}
						canReadWorkspace={canListResources}
						onDraft={(next) => {
							// A running save owns the draft; edits wait until it finishes.
							if (!saving) {
								clearSaveErrors();
								setDraft(next);
							}
						}}
						onBack={() => {
							setView("overview");
						}}
						onDelete={() => {
							setModal({ kind: "delete" });
						}}
						onSaved={(next) => {
							setNotice(next);
							void refresh();
						}}
						saving={saving}
						refusedFolder={refusedFolder}
						leftover={leftover}
						onSave={async (saved, volume, validate) => {
							return await saveSettings({
								resource,
								environmentId: environmentId ?? "",
								regions,
								base,
								defaults,
								draft: saved,
								volume,
								validate,
							});
						}}
					/>
				</SettingsSaveErrorsContext>
			)}

			<Dialog
				open={modal !== null && modal.kind !== "delete"}
				onOpenChange={(open: boolean) => {
					if (!open) setModal(null);
				}}
			>
				{modal?.kind === "spec" && (
					<SpecDialogContent
						resourceName={resource.name}
						deployments={specDeployments}
						deploymentId={modal.deploymentId}
						compareId={modal.compareId}
						onChange={(deploymentId, compareId) => {
							setModal({ ...modal, deploymentId, compareId });
						}}
					/>
				)}
				{modal?.kind === "rollback" && (
					<RollbackDialogContent
						resourceName={resource.name}
						target={modal.target}
						current={modal.current}
						regions={modal.regions}
						options={rollbackOptions(modal.regions)}
						onTarget={(target) => {
							setModal({ ...modal, target, idempotencyKey: crypto.randomUUID() });
						}}
						pending={deploy.isPending}
						onConfirm={async () => await handleRollback(modal.target, modal.regions, modal.idempotencyKey)}
					/>
				)}
				{modal?.kind === "redeploy" && (
					<RedeployDialogContent
						resourceName={resource.name}
						running={(modal.sources ?? redeploySources).map((s) => s.deployment)}
						pending={redeploying}
						onConfirm={async () => await handleRedeploy(modal.sources ?? withKeys(redeploySources))}
					/>
				)}
			</Dialog>
			<DeleteResourceDialog
				open={modal?.kind === "delete"}
				onOpenChange={(open) => {
					if (!open) setModal(null);
				}}
				resource={resource}
				confirmLabel={`Delete ${resource.name}`}
				asQuestion={false}
				pending={del.isPending}
				onConfirm={() => {
					void handleDelete();
				}}
			/>
		</Page>
	);
}
