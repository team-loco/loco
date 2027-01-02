import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import {
	ArrowLeftIcon,
	CalendarIcon,
	ClockIcon,
	EllipsisIcon,
	PauseIcon,
	PlayIcon,
	ScrollTextIcon,
	Settings2Icon,
	Trash2Icon,
} from "lucide-react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import type { Build } from "@gen/loco/build/v1/build_pb";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { type Deployment, DeploymentTrigger } from "@gen/loco/deployment/v1/deployment_pb";
import { deleteResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { useHeldRead } from "@/hooks/useHeldError";
import { DeleteResourceDialog } from "@/components/DeleteResourceDialog";
import { Button } from "@/components/design/Button";
import { Dialog } from "@/components/design/Dialog";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { withCode } from "@/components/design/InlineCode";
import { EmptyState } from "@/components/design/EmptyState";
import { Page } from "@/components/design/Page";
import { ToggleChip } from "@/components/design/ToggleChip";
import { Notice } from "@/components/design/Notice";
import { ResourceStatusBadge, StatusBadge } from "@/components/design/StatusBadge";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { useWidth } from "@/hooks/useWidth";
import { invalidateWorkspaceResources } from "@/hooks/workspace-resources";
import { configuredJob, describeSchedule, isManualJob } from "@/lib/job";
import { deploymentImage, deploymentRegions, getJobSpec, principalLabel } from "@/lib/deployment-utils";
import { windowValues } from "@/lib/obs-time";
import { toastConnectError } from "@/lib/error-handler";
import { useEnvironments } from "@/hooks/useEnvironment";
import { environmentStatus } from "@/lib/resource-status";
import { buildLogsPath, observabilityPath, resourcesPath, withEnv } from "@/lib/routes";
import { formatDateTime, formatRelative, maybeTsMs } from "@/lib/time";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { DeploymentProgress } from "@/pages/resource/DeploymentProgress";
import { DeploymentsSection } from "@/pages/resource/DeploymentsSection";
import { resourceConfiguration } from "@/lib/resource-regions";
import { NotInEnvironment } from "@/pages/resource/NotInEnvironment";
import { RollbackDialogContent } from "@/pages/resource/Dialogs";
import { VolumeLine } from "@/pages/volume/VolumeLine";
import { type RegionView, buildRegions, rollbackChoices, specChoices } from "@/pages/resource/model";
import { createDeployments } from "@/pages/resource/redeploy";
import { Switcher } from "@/pages/resource/ResourceHeader";
import { SpecDialogContent } from "@/pages/resource/SpecDialog";

import { BUCKETS, DEFAULT_RANGE, RANGES } from "./chart";
import { JobChart } from "./JobChart";
import { JobIncident } from "./JobIncident";
import { JobRegions } from "./JobRegions";
import { JobSchedule } from "./JobSchedule";
import { runLogQuery } from "./runs";
import { JOB_STATE_STYLE, jobBadge, jobSnapshot, jobState } from "./state";
import { JobRuns, RUN_PARAMS } from "./JobRuns";
import { RunNowDialog } from "./RunNowDialog";
import { JobTimeZoneContext } from "./useJobTime";
import { JobRunSheet } from "./JobRunSheet";
import { JobSettingsView } from "./JobSettings";
import { useJobActions } from "./useJobActions";
import { useJobActivity } from "./useJobActivity";

const CLOCK_TICK_MS = 30_000;

type Modal =
	| { kind: "spec"; deploymentId: string; compareId: string | null; shown: Deployment[] }
	| {
			kind: "rollback";
			target: Deployment;
			current: Deployment | undefined;
			regions: string[];
			/** Sent by every confirm of this rollback, so a retry after a lost reply rolls back once. */
			idempotencyKey: string;
	  }
	| { kind: "delete" };

/** The page of a job: its schedule, runs and deployments in one environment. */
export function JobPage({
	resource,
	environmentId,
	deployments,
	currentDeployments,
	refresh,
}: {
	resource: Resource;
	environmentId: string | undefined;
	deployments: Deployment[];
	currentDeployments: Deployment[];
	refresh: () => Promise<void>;
}) {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const navigate = useNavigate();
	const transport = useTransport();
	const queryClient = useQueryClient();
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const pref = useTimePreferences();
	const [titleWidth, measureTitle] = useWidth();
	const { holds } = useMyScopes();
	const [{ run: runId, env, tab, runs: runsRange }, setParams] = useQueryStates({
		run: RUN_PARAMS.run,
		env: parseAsString,
		tab: parseAsStringLiteral(["overview", "settings"] as const).withDefault("overview"),
		runs: parseAsStringLiteral(RANGES.map((r) => r.value)),
	});
	const [modal, setModal] = useState<Modal | null>(null);
	const [settingsOpened, setSettingsOpened] = useState(tab === "settings");
	if (tab === "settings" && !settingsOpened) setSettingsOpened(true);
	const envId = environmentId ?? "";
	const actions = useJobActions(resource.id, envId, resource.name);
	const deploy = useMutation(createDeployment);
	const del = useMutation(deleteResource, {
		onSuccess: async () => {
			await invalidateWorkspaceResources(queryClient, transport, resource.workspaceId);
		},
	});

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const environment = environmentStatus(resource, environmentId);
	const { environments } = useEnvironments();
	const [runOpen, setRunOpen] = useState(false);
	const [runIds, setRunIds] = useState<readonly string[]>([]);
	const envName = environments.find((e) => e.id === environmentId)?.name;
	const config = configuredJob(resource, envId);
	const regions: RegionView[] = buildRegions(resource, deployments, envId, environment, currentDeployments);
	const version = [...regions.map((r) => r.current), ...deployments]
		.map((d) => (d === undefined ? undefined : getJobSpec(d)))
		.find((spec) => spec !== undefined);
	const running = regions.find((r) => r.current !== undefined)?.current ?? deployments[0];
	const runningImage = running === undefined ? "" : deploymentImage(running);
	const canWrite = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.WRITE, resource.id);
	const canDelete = hasWs && holds(activeOrgId, activeWorkspaceId, Scope.ADMIN, resource.id);
	const envParam: Record<string, string> = env === null ? {} : { env };
	const logsLink = (query: string | null, window: { from: number; to: number } | null = null): string | undefined =>
		hasWs
			? observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
					...envParam,
					r: [resource.slug],
					q: query,
					...(window === null ? {} : windowValues({ kind: "absolute", ...window })),
				})
			: undefined;
	const runLogsLink = (id: string, from: number, to: number) => logsLink(runLogQuery(id), { from, to });
	const buildLogsHref = (buildId: string, build?: Build) =>
		hasWs ? buildLogsPath(activeOrgId, activeWorkspaceId, buildId, build) : undefined;
	const regionNames = regions.map((r) => r.name);
	const specDeployments = specChoices(modal?.kind === "spec" ? modal.shown : [], [], regions);
	const rollbackOptions = (names: string[]) => rollbackChoices(names, regions, specDeployments);

	const handleRollback = async (target: Deployment, names: string[], idempotencyKey: string) => {
		if (!canWrite) return null;
		const failures = await createDeployments(
			deploy.mutateAsync,
			resource.id,
			[{ deployment: target, regions: names, idempotencyKey }],
			DeploymentTrigger.ROLLBACK,
		);
		if (failures.length === 0) setModal(null);
		await refresh();
		if (failures.length > 0) toast.error(failures.join("\n"));
		else toast.info(withCode`Rolling back ${resource.name}`);
		return failures.length > 0 ? failures.join("\n") : null;
	};
	const handleDelete = async () => {
		try {
			await del.mutateAsync({ resourceId: resource.id });
			toast.success(withCode`Deleted ${resource.name}`);
			setModal(null);
			if (hasWs) void navigate(withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env));
		} catch (err) {
			toastConnectError(err, "Failed to delete resource");
		}
	};

	// A job runs only where it has settings, and one action at a time.
	const ready = config !== undefined && !actions.pending;
	const canAct = canWrite && ready;
	// A run starts only in a region that holds a placed version.
	const runnable = (environment?.regions ?? []).filter((r) => r.placedDeploymentId !== "").map((r) => r.region);
	let runBlocked: string | undefined;
	if (runnable.length === 0) {
		const deploying = environment?.regions.some((r) => r.deploymentId !== "") === true;
		runBlocked = deploying ? "Wait for the deploy to finish." : "Deploy the job first.";
	}
	// Settings mount on first open and stay mounted, only where the job has settings.
	const showSettings = config !== undefined && settingsOpened;
	const writeHint = canWrite ? undefined : NEEDS_WRITE;
	const snapshot = jobSnapshot(environment);
	const chartRange = runsRange ?? DEFAULT_RANGE;
	const rangeMs = RANGES.find((r) => r.value === chartRange)?.ms ?? 0;
	const { query: activityQuery, startMs } = useJobActivity({
		environmentId: envId,
		resourceIds: [resource.id],
		windowMs: rangeMs,
		bucketCount: BUCKETS[chartRange],
		nowMs,
	});
	const activityError = useHeldRead(activityQuery);
	const activity = activityQuery.data?.jobs.find((c) => c.resourceId === resource.id);
	const last = activity?.lastFinishedRun ?? snapshot.last;
	const upcoming = (activity?.nextRuns ?? []).map((t) => maybeTsMs(t) ?? 0);
	const configured = Object.entries(config?.regions ?? {})
		.filter(([, target]) => target.enabled)
		.map(([name]) => name);
	const schedule = config?.schedule ?? version?.schedule ?? "";
	const paused = !isManualJob(schedule) && config?.paused === true;
	const state = jobState(paused, snapshot.actives, last, schedule);
	const failed = state === "failing" ? last : undefined;
	const timeZone = (config?.timeZone ?? version?.timeZone ?? "") || "UTC";
	const nextLabel = upcoming[0] === undefined ? "" : formatDateTime(upcoming[0], false, false, { ...pref, timeZone });
	const pausedBy = activity?.pause?.pausedBy;
	const pausedAt = maybeTsMs(activity?.pause?.pausedAt);
	const badge = jobBadge(environment?.status, state, schedule);
	const changeSchedule = () => {
		void setParams({ tab: "settings" }, { history: "push" }).then(() => {
			requestAnimationFrame(() => document.getElementById("set-schedule")?.scrollIntoView());
		});
	};
	const openRollback = (
		target: Deployment,
		current: Deployment | undefined,
		names: string[] = deploymentRegions(target),
	) => {
		if (canWrite) setModal({ kind: "rollback", target, current, regions: names, idempotencyKey: crypto.randomUUID() });
	};
	const compareSpecs = (from: Deployment, to: Deployment) => {
		setModal({ kind: "spec", deploymentId: from.id, compareId: to.id, shown: [from, to] });
	};
	const page = (
		<Page className="gap-5">
			<div className="flex flex-wrap items-start justify-between gap-4">
				<div className="flex min-w-0 grow basis-64 flex-col gap-2">
					<div className="flex flex-wrap items-center gap-3">
						<div className="flex items-center gap-1">
							<h1
								ref={measureTitle}
								className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all"
							>
								{resource.name}
							</h1>
							<Switcher current={resource} environmentId={envId} offset={titleWidth + 4} />
						</div>
						<span
							data-slot="job-type"
							className="inline-flex h-6 items-center gap-[5px] rounded-[5px] px-2 text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line2)] [&_svg]:size-3.5 [&_svg]:text-fg3"
						>
							<ClockIcon />
							Job
						</span>
						{badge === "health" && <ResourceStatusBadge status={environment?.status} />}
						{badge === "run" && <StatusBadge {...JOB_STATE_STYLE[state]} />}
					</div>
					{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
					{tab === "settings" && !isManualJob(schedule) && (
						<span className="text-[14px] text-fg2">
							{describeSchedule(schedule)} <span className="text-fg3">({timeZone})</span>
						</span>
					)}
				</div>
				<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
					<Button
						variant="outline"
						size="sm"
						disabled={!canAct || runBlocked !== undefined}
						title={writeHint ?? runBlocked}
						onClick={() => {
							setRunOpen(true);
						}}
					>
						<PlayIcon />
						Run now
					</Button>
					<ToggleChip
						variant="button"
						className="h-7.5 px-2.5 text-[12.5px]"
						pressed={tab === "settings"}
						onPressedChange={(pressed) => {
							void setParams({ tab: pressed ? "settings" : null }, { history: "push" });
						}}
					>
						<Settings2Icon />
						Resource settings
					</ToggleChip>
					<DropdownMenu>
						<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
							<EllipsisIcon />
						</DropdownMenuTrigger>
						<DropdownMenuContent align="end" className="w-auto min-w-[200px] rounded-lg p-1">
							{!isManualJob(schedule) && (
								<DropdownMenuItem disabled={!canAct} title={writeHint} onClick={() => void actions.setPaused(!paused)}>
									{paused ? <PlayIcon className="text-fg3" /> : <PauseIcon className="text-fg3" />}
									{paused ? "Resume schedule" : "Pause schedule"}
								</DropdownMenuItem>
							)}
							{resource.partial === undefined && (
								<DropdownMenuItem disabled={environmentId === undefined} onClick={changeSchedule}>
									<CalendarIcon className="text-fg3" />
									Change schedule
								</DropdownMenuItem>
							)}
							<DropdownMenuItem disabled={logsLink(null) === undefined} render={<Link to={logsLink(null) ?? ""} />}>
								<ScrollTextIcon className="text-fg3" />
								Logs
							</DropdownMenuItem>
							<DropdownMenuSeparator />
							<DropdownMenuItem
								variant="destructive"
								disabled={!canDelete}
								title={canDelete ? undefined : NEEDS_ADMIN}
								onClick={() => {
									setModal({ kind: "delete" });
								}}
							>
								<Trash2Icon />
								Delete resource
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
				</div>
			</div>

			{tab === "settings" && (
				<div className="flex items-center gap-3 border-b border-line pb-3.5">
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							void setParams({ tab: null }, { history: "push" });
						}}
					>
						<ArrowLeftIcon />
						Overview
					</Button>
					<span className="text-[13px] text-fg3">
						Settings for {resource.name}
						{envName === undefined ? "" : ` in ${envName}`}
					</span>
				</div>
			)}
			{tab === "settings" && environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to edit this job's settings.</EmptyState>
			)}
			{environmentId !== undefined && config === undefined && (
				<NotInEnvironment resource={resource} environmentId={environmentId} onAdded={refresh} />
			)}
			{showSettings && (
				<div hidden={tab !== "settings"}>
					<JobSettingsView
						resource={resource}
						environmentId={envId}
						config={config}
						version={version}
						image={runningImage}
						build={version?.build}
						canWrite={canWrite}
						canDelete={canDelete}
						onDelete={() => {
							setModal({ kind: "delete" });
						}}
						onSaved={refresh}
						nextMs={upcoming}
						nowMs={nowMs}
					/>
				</div>
			)}
			{tab !== "settings" && config !== undefined && (
				<>
					<DeploymentProgress
						workspaceId={resource.workspaceId}
						regions={regions}
						logsHref={logsLink(null)}
						buildLogsHref={buildLogsHref}
						canWrite={canWrite}
						onCompare={compareSpecs}
						onRollback={openRollback}
					/>
					{environmentId !== undefined && (
						<>
							{paused && !isManualJob(schedule) && (
								<Notice
									tone="info"
									action={
										<Button
											variant="outline"
											size="sm"
											disabled={!canAct}
											title={writeHint}
											onClick={() => void actions.setPaused(false)}
										>
											Resume schedule
										</Button>
									}
								>
									Schedule paused
									{pausedBy === undefined ? "" : ` by ${principalLabel(pausedBy)}`}
									{pausedAt === undefined ? "" : ` ${formatRelative(pausedAt, nowMs, { past: true })}`}. No runs start
									until you resume it.{runBlocked === undefined ? " Run now still works." : ""}
								</Notice>
							)}
							{snapshot.actives.map((run) => (
								<JobIncident
									key={run.id}
									run={run}
									kind="running"
									showRegion={configured.length > 1}
									nowMs={nowMs}
									canWrite={canWrite}
									canceling={actions.pending}
									onOpenRun={(id) => void setParams({ run: id })}
									onCancel={(id) => void actions.cancelRun(id)}
								/>
							))}
							{snapshot.actives.length === 0 && failed !== undefined && (
								<JobIncident
									run={failed}
									kind="failed"
									showRegion={configured.length > 1}
									nowMs={nowMs}
									canWrite={canWrite}
									canceling={actions.pending}
									onOpenRun={(id) => void setParams({ run: id })}
									onCancel={(id) => void actions.cancelRun(id)}
								/>
							)}
							<JobSchedule
								schedule={schedule}
								timeZone={timeZone}
								image={runningImage}
								command={[...(version?.command ?? []), ...(version?.args ?? [])].join(" ")}
								regions={configured}
								paused={paused}
								last={last}
								upcoming={upcoming}
								nowMs={nowMs}
								onChange={resource.partial === undefined ? changeSchedule : undefined}
								onOpenRun={(id) => void setParams({ run: id })}
							/>
							<JobRegions
								regions={snapshot.regions}
								paused={paused}
								nowMs={nowMs}
								onOpenRun={(id) => void setParams({ run: id })}
							/>
							<JobChart
								activity={activity}
								loading={activityQuery.isPending}
								error={activityError}
								onRetry={activityQuery.refetch}
								range={chartRange}
								onRange={(next) => void setParams({ runs: next }, { history: "replace" })}
								startMs={startMs}
								selectedRunId={runId}
								firstRun={nextLabel}
								manual={isManualJob(schedule)}
								runBlocked={runBlocked}
								onOpenRun={(id) => void setParams({ run: id })}
							/>
						</>
					)}
					{environmentId !== undefined && (
						<VolumeLine resource={resource} environmentId={environmentId} envName={env} />
					)}
					<DeploymentsSection
						runs={
							environmentId === undefined ? undefined : (
								<JobRuns
									onLoaded={setRunIds}
									resourceId={resource.id}
									schedule={schedule}
									runBlocked={runBlocked}
									environmentId={envId}
									regions={regionNames}
									nowMs={nowMs}
								/>
							)
						}
						resourceName={resource.name}
						environmentId={environmentId}
						nowMs={nowMs}
						resourceId={resource.id}
						workspaceId={resource.workspaceId}
						sourceConfigured={resourceConfiguration(resource, envId) !== undefined}
						regions={regions}
						buildLogsHref={buildLogsHref}
						canWrite={canWrite}
						onRollback={openRollback}
						onViewSpec={(dep, shown) => {
							setModal({ kind: "spec", deploymentId: dep.id, compareId: null, shown: [dep, ...shown] });
						}}
						onCompareSpec={compareSpecs}
					/>
				</>
			)}
			{runOpen && (
				<RunNowDialog
					name={resource.name}
					regions={runnable}
					pending={actions.pending}
					onClose={() => {
						setRunOpen(false);
					}}
					onConfirm={(selected) => {
						setRunOpen(false);
						void actions.runNow(selected);
					}}
				/>
			)}
			<JobRunSheet
				runIds={runIds}
				timeZone={timeZone === "UTC" ? "" : timeZone}
				imageOf={(deploymentId) => {
					const dep = deployments.find((d) => d.id === deploymentId);
					return dep === undefined ? "" : deploymentImage(dep);
				}}
				onRunAgain={() => {
					setRunOpen(true);
				}}
				runId={runId}
				resourceId={resource.id}
				workspaceId={resource.workspaceId}
				environmentId={envId}
				nowMs={nowMs}
				canWrite={canWrite}
				runBlocked={runBlocked}
				canceling={actions.pending}
				logsHref={runLogsLink}
				onCancel={(id) => void actions.cancelRun(id)}
				onOpenRun={(id) => void setParams({ run: id })}
				onClose={() => void setParams({ run: null })}
			/>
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
	return <JobTimeZoneContext value={timeZone}>{page}</JobTimeZoneContext>;
}
