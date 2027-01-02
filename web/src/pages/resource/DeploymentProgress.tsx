import type { Build } from "@gen/loco/build/v1/build_pb";
import { useMutation, useQuery } from "@connectrpc/connect-query";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import {
	cancelDeployment,
	getDeploymentCancelImpact,
} from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import {
	type Activity,
	type Deployment,
	DeploymentStatus,
	type FinishedRegion,
	type RegionDeploymentTarget,
} from "@gen/loco/deployment/v1/deployment_pb";
import { BellIcon, ChevronDownIcon, GitCompareIcon, Undo2Icon, XIcon } from "lucide-react";
import { Link } from "react-router";
import { Fragment, type ReactElement, type ReactNode, useEffect, useId, useState } from "react";
import { PartialError } from "@/components/design/ErrorState";
import { ImageRef } from "@/components/design/ImageRef";
import { toast } from "@/lib/toast";

import { Button } from "@/components/design/Button";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { Checkbox } from "@/components/design/Checkbox";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/design/Collapsible";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { type Glyph, StatusGlyph } from "@/components/design/StatusGlyph";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDeploymentWatch } from "@/hooks/useDeploymentWatch";
import { useNow } from "@/hooks/useNow";
import { cancelable, canceledNote, placementReadyLabel } from "@/lib/activity-deploys";
import {
	deploymentBuild,
	deploymentProblem,
	getJobSpec,
	getServiceSpec,
	isInFlight,
	placementIn,
	placementPhase,
	regionTarget,
} from "@/lib/deployment-utils";
import { shortSha } from "@/lib/github-source";
import { toastConnectError } from "@/lib/error-handler";
import { observabilityPath } from "@/lib/routes";
import { formatCpu, formatMemory, parseCpuMilli, parseMemMi } from "@/lib/quantity";
import { formatDuration, formatFullTime, maybeTsMs, tsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { buildMessage, buildNote, buildTookMs, buildPollInterval } from "./builds";
import { BuildLog } from "./BuildsTable";
import {
	type FlowState,
	type RolloutStep,
	deploymentElapsedMs,
	laneState,
	progressDeployments,
	rolloutActivity,
	rolloutHeadline,
	rolloutSteps,
	servingDeployments,
	showsRolloutCard,
	triggeredByLabel,
} from "./deployment-progress";
import { ProblemBanner, ReplicaGroups } from "./DeploymentRollout";
import {
	type RegionProblem,
	type RegionView,
	depImage,
	depTag,
	problemRegions,
	regionDeployment,
	regionProblem,
	tookMs,
} from "./model";
import { type FlowNode, RolloutFlow } from "./RolloutFlow";
import { withCode } from "@/components/design/InlineCode";
import { useHeldRead } from "@/hooks/useHeldError";

function regionPhase(m: RolloutMember): DeploymentStatus {
	const placement = placementIn(m.deployment, m.region.name);
	return placement === undefined ? m.deployment.status : placementPhase(placement.status);
}

interface RolloutMember {
	region: RegionView;
	deployment: Deployment;
	previous: Deployment | undefined;
	activity: readonly Activity[];
	connectionError: string | undefined;
}

/** Step states the card opens by itself. */
const IN_PROGRESS = new Set<FlowState>(["active", "retry", "failed"]);

/** The step a rollout opens by itself: the build while it runs or failed, then the first region rolling out or failed. */
function progressStepKey(steps: readonly RolloutStep[], lanes: readonly { node: FlowNode }[]): string | null {
	const step = steps.find((s) => IN_PROGRESS.has(s.state));
	if (step === undefined) return null;
	if (step.key === "build") return "build";
	const lane = lanes.find((l) => IN_PROGRESS.has(l.node.state)) ?? lanes[0];
	return lane === undefined || lane.node.closed === true ? null : lane.node.key;
}

const HEADLINE_GLYPH: Record<"run" | "ok" | "warn" | "err" | "off", Glyph> = {
	run: "spin",
	ok: "ok",
	warn: "warn",
	err: "err",
	off: "off",
};

function sizeLabel({ cpu, memory }: RegionDeploymentTarget): string {
	const parts = [
		cpu === undefined ? "" : formatCpu(parseCpuMilli(cpu)),
		memory === undefined ? "" : formatMemory(parseMemMi(memory)),
	];
	return parts.filter(Boolean).join(", ");
}

function ProgressPanel({
	members,
	workspaceId,
	logsHref,
	regionLogsHref,
	buildLogsHref,
	canWrite,
	onCompare,
	onRollback,
	onDismiss,
}: {
	members: readonly [RolloutMember, ...RolloutMember[]];
	workspaceId: string;
	logsHref: string | undefined;
	/** The logs of one region's replicas. */
	regionLogsHref: ((region: string) => string | undefined) | undefined;
	buildLogsHref: (buildId: string, build?: Build) => string | undefined;
	canWrite: boolean;
	/** Opens the spec of `to` compared with the spec of `from`. */
	onCompare: (from: Deployment, to: Deployment) => void;
	/** Opens the rollback of `current` to the earlier deployment `target`. */
	onRollback: (target: Deployment, current: Deployment) => void;
	onDismiss: () => void;
}) {
	const titleId = useId();
	const { activeOrgId } = useOrgWorkspace();
	const [selectedRegion, setSelectedRegion] = useState(members[0].region.name);
	// The step the user opened or closed.
	const [chosenStep, setChosenStep] = useState<string | null | undefined>(undefined);
	const [shownStep, setShownStep] = useState<string | null>(null);
	const member = members.find((m) => m.region.name === selectedRegion) ?? members[0];
	const { region, deployment, previous, activity, connectionError } = member;
	const phase = deployment.status;
	const live = isInFlight(phase);
	const nowMs = useNow(live ? 1000 : 60000).getTime();
	const service = getServiceSpec(deployment);
	const jobSpec = getJobSpec(deployment);
	const job = jobSpec !== undefined;
	const spec = service ?? jobSpec;
	const size = regionTarget(spec, region.name);
	const placement = placementIn(deployment, region.name);
	const problem = deploymentProblem(deployment);
	const buildId = deploymentBuild(deployment)?.buildId ?? "";
	const buildQuery = useQuery(
		getBuild,
		{ buildId },
		{
			enabled: buildId !== "",
			refetchInterval: (query) => buildPollInterval(query.state.data?.build),
		},
	);
	const buildError = useHeldRead(buildQuery);
	const [confirmingCancel, setConfirmingCancel] = useState(false);
	const [rollbackFinished, setRollbackFinished] = useState(false);
	const cancel = useMutation(cancelDeployment);
	const impactQuery = useQuery(
		getDeploymentCancelImpact,
		{ deploymentId: deployment.id },
		{ enabled: confirmingCancel },
	);
	const finished = impactQuery.data?.finishedRegions ?? [];
	const confirmCancel = () => {
		cancel.mutate(
			{ deploymentId: deployment.id, rollbackFinishedRegions: rollbackFinished },
			{
				onSuccess: (res) => {
					toast.success(
						res.rollbackDeploymentIds.length > 0
							? withCode`Canceled ${depTag(deployment)} and queued a rollback`
							: withCode`Canceled ${depTag(deployment)}`,
					);
					setConfirmingCancel(false);
					setRollbackFinished(false);
				},
				onError: (err) => {
					toastConnectError(err, withCode`Could not cancel ${depTag(deployment)}`);
				},
			},
		);
	};
	const build = buildQuery.data?.build;
	const canceled = phase === DeploymentStatus.CANCELED;
	const earlier = previous !== undefined && previous.id !== deployment.id ? previous : undefined;
	const failed = phase === DeploymentStatus.FAILED;
	// A volume takes one writer, so a service that has one can't roll.
	const stopsFirst = live && earlier !== undefined && service?.volume !== undefined;
	const { refetch: refetchBuild } = buildQuery;
	// The deployment reports a failure before the next build poll.
	useEffect(() => {
		if (failed && buildId !== "") void refetchBuild();
	}, [failed, buildId, refetchBuild]);
	const stillServing =
		failed || (live && problem !== undefined)
			? servingDeployments(region.status?.replicas ?? []).find((d) => d.id !== deployment.id)
			: undefined;
	const servingDeployment = regionDeployment(region, stillServing?.id);
	const servingNow =
		servingDeployment === undefined || stillServing === undefined
			? undefined
			: { deployment: servingDeployment, readyReplicas: stillServing.readyReplicas };
	const feed = rolloutActivity(activity, region.name, live ? (placement?.currentRevision ?? 0n) : 0n);
	const elapsed = deploymentElapsedMs(deployment, nowMs, feed.restart);
	const headline = rolloutHeadline(deployment, elapsed);
	const buildHref = buildId === "" ? undefined : buildLogsHref(buildId, build);
	const fields: [string, ReactNode][] = [];
	const image = depImage(deployment);
	if (image !== "") fields.push(["Image", <ImageRef key="image" image={image} />]);
	const regionSizes = Object.entries(spec?.regions ?? {}).map(([name, target]) => [name, sizeLabel(target)] as const);
	if (new Set(regionSizes.map(([, label]) => label)).size > 1)
		fields.push(...regionSizes.map(([name, label]): [string, string] => [`Size in ${name}`, label]));
	else if (size?.cpu !== undefined && size.memory !== undefined) fields.push(["Size", sizeLabel(size)]);
	else {
		if (size?.cpu !== undefined) fields.push(["CPU", formatCpu(parseCpuMilli(size.cpu))]);
		if (size?.memory !== undefined) fields.push(["Memory", formatMemory(parseMemMi(size.memory))]);
	}
	if (size?.minReplicas !== undefined && size.maxReplicas !== undefined)
		fields.push([
			"Replicas",
			size.minReplicas === size.maxReplicas
				? String(size.minReplicas)
				: `${size.minReplicas}–${size.maxReplicas} (autoscaling)`,
		]);
	if (service?.port !== undefined) fields.push(["Port", String(service.port)]);
	if (service?.healthCheck !== undefined)
		fields.push(["Health check", `${service.healthCheck.path} every ${service.healthCheck.intervalSeconds}s`]);
	const steps = rolloutSteps(deployment, buildId !== "");
	const buildStep = steps.find((step) => step.key === "build");
	const deployState = steps.find((step) => step.key === "deploy")?.state ?? "pending";
	const buildTook = build === undefined ? undefined : buildTookMs(build);
	const buildNode: FlowNode = {
		key: "build",
		label: "Build",
		state: buildStep?.state ?? "skipped",
		duration:
			buildStep === undefined
				? "skipped"
				: buildStep.state === "pending" || buildTook === undefined
					? ""
					: formatDuration(buildTook, { seconds: true }),
		extra: "",
	};
	const deployTook = tookMs(deployment);
	const lanes = members.map((m) => {
		const state = laneState(regionPhase(m), deployState, problem !== undefined);
		const memberPlacement = placementIn(m.deployment, m.region.name);
		const started = state !== "pending" && memberPlacement !== undefined;
		return {
			region: m.region.name,
			node: {
				key: `rg:${m.region.name}`,
				label: "Deploy",
				state,
				duration: state === "done" && deployTook !== undefined ? formatDuration(deployTook, { seconds: true }) : "",
				extra: started && !job ? `${placementReadyLabel(m.deployment, memberPlacement)} ready` : "",
				// A job has no replicas, so its deploy step has nothing to open.
				closed: job,
			},
		};
	});
	const autoStep = progressStepKey(steps, lanes);
	// Until the user picks, the step in progress opens and stays open once the rollout ends.
	const openStep = chosenStep === undefined ? (autoStep ?? shownStep) : chosenStep;
	// The panel keeps showing the closed step while it animates shut.
	if (openStep !== null && openStep !== shownStep) setShownStep(openStep);
	// The open region is the selected one, so the card's note, replicas and links describe it.
	if (openStep?.startsWith("rg:") === true && openStep.slice(3) !== selectedRegion)
		setSelectedRegion(openStep.slice(3));
	const toggleStep = (key: string) => {
		setChosenStep(openStep === key ? null : key);
	};
	const stepNote = (step: RolloutStep | undefined): string => {
		if (step === undefined || step.state === "pending") return "";
		if (step.key === "build") {
			if (step.state === "done") return build?.imageDigest ? build.imageDigest.slice(0, 15) : "Image ready";
			if (step.state === "active") return buildNote(build);
			// The problem banner above already says why a failed step failed.
			if (step.state !== "failed" || problem !== undefined) return "";
			return (build === undefined ? undefined : buildMessage(build)) ?? "Build failed";
		}
		if (step.state === "failed") return problem === undefined ? "Rollout failed" : "";
		if (step.state === "stopped") return "Canceled";
		return step.state === "done" ? "Ready" : "";
	};
	const openRegion = shownStep?.startsWith("rg:") === true ? shownStep.slice(3) : undefined;
	const detailNote =
		shownStep === "build" ? stepNote(buildStep) : stepNote(steps.find((step) => step.key === "deploy"));
	const detailHref = shownStep === "build" ? buildHref : regionLogsHref?.(openRegion ?? "");
	const detailLink =
		detailHref === undefined ? null : (
			<Button variant="link" className="ml-auto" nativeButton={false} render={<Link to={detailHref} />}>
				Open in Logs
			</Button>
		);
	return (
		<section aria-labelledby={titleId} className="flex min-w-0 flex-col gap-4 rounded-card bg-panel px-5 py-[18px]">
			<div className="flex flex-wrap items-start gap-3">
				<div className="flex min-w-0 flex-[1_1_15rem] flex-col gap-1">
					<div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
						<StatusGlyph glyph={HEADLINE_GLYPH[headline.tone]} className="size-4" />
						<h2
							id={titleId}
							className={cn("m-0 text-[15.5px] font-medium break-words", headline.tone === "err" && "text-err")}
						>
							{headline.title}
						</h2>
						{headline.when !== "" && (
							<span
								title={
									feed.restart === undefined
										? "Time since the deployment was created"
										: "Time since the restart started"
								}
								className="font-mono text-[13px] text-fg3 tabular-nums"
							>
								{headline.when}
							</span>
						)}
					</div>
					{canceled && canceledNote(deployment) !== undefined && (
						<p className="m-0 text-[12.5px] text-fg2">{canceledNote(deployment)}</p>
					)}
				</div>
				<div className="flex shrink-0 flex-wrap items-center gap-1.5">
					{activeOrgId !== null && (
						<Button
							variant="outline"
							size="sm"
							nativeButton={false}
							render={
								<Link
									to={observabilityPath(activeOrgId, workspaceId, "events", { q: `deployment:${deployment.id}` })}
								/>
							}
						>
							<BellIcon />
							Events
						</Button>
					)}
					{earlier !== undefined && (
						<Button
							variant="outline"
							size="sm"
							onClick={() => {
								onCompare(earlier, deployment);
							}}
						>
							<GitCompareIcon />
							Compare spec
						</Button>
					)}
					{earlier !== undefined && failed && (
						<Button
							variant="outline"
							size="sm"
							disabled={!canWrite}
							title={canWrite ? undefined : NEEDS_WRITE}
							onClick={() => {
								onRollback(earlier, deployment);
							}}
						>
							<Undo2Icon />
							Roll back
						</Button>
					)}
					{cancelable(deployment) ? (
						<Button
							variant="outline"
							size="sm"
							disabled={!canWrite}
							onClick={() => {
								setConfirmingCancel(true);
							}}
						>
							Cancel
						</Button>
					) : (
						!live && (
							<Button
								variant="ghost"
								size="icon-sm"
								aria-label="Dismiss"
								onClick={() => {
									onDismiss();
								}}
							>
								<XIcon />
							</Button>
						)
					)}
				</div>
			</div>
			{connectionError !== undefined && (
				<p role="status" className="m-0 text-[13px] text-warn-fg">
					Disconnected. Reconnecting… {connectionError}
				</p>
			)}
			<ProblemBanner
				deployment={deployment}
				workspaceId={workspaceId}
				logsHref={openStep?.startsWith("rg:") === true ? undefined : logsHref}
				serving={servingNow}
				deployTimeoutSeconds={service?.failurePolicy?.deployTimeoutSeconds}
			/>
			{stopsFirst && (
				<p className="m-0 text-[13px] text-fg2">
					The old version stops first, then the new one starts on the same volume.
				</p>
			)}
			<div className="flex min-w-0 flex-col gap-3">
				<RolloutFlow
					triggeredBy={triggeredByLabel(deployment)}
					deploymentId={deployment.id}
					build={buildNode}
					lanes={lanes}
					open={openStep}
					onToggle={toggleStep}
				/>
				<Collapsible open={openStep !== null}>
					<CollapsibleContent>
						<div className="flex flex-col gap-2.5 rounded-lg bg-background px-3.5 py-3 ring-1 ring-line ring-inset">
							{detailNote !== "" && (
								<p className="m-0 min-w-0 text-[12.5px] text-fg2 [overflow-wrap:anywhere]">{detailNote}</p>
							)}
							{shownStep === "build" && (
								<div className="flex items-center justify-between gap-3">
									<h3 className="m-0 text-[12px] font-medium text-fg3">Build log</h3>
									{detailLink}
								</div>
							)}
							{shownStep === "build" && build !== undefined && <BuildLog build={build} workspaceId={workspaceId} />}
							{openRegion !== undefined && (
								<ReplicaGroups deployment={deployment} region={openRegion} action={detailLink} />
							)}
						</div>
					</CollapsibleContent>
				</Collapsible>
			</div>
			{fields.length > 0 && (
				<Collapsible>
					<CollapsibleTrigger className="group flex items-center gap-1 text-[12.5px] text-fg3 hover:text-foreground">
						Spec
						<ChevronDownIcon className="size-3 transition-transform group-data-panel-open:rotate-180 motion-reduce:transition-none" />
					</CollapsibleTrigger>
					<CollapsibleContent>
						<dl className="mt-2.5 mb-0 grid gap-x-6 gap-y-2.5 sm:grid-cols-2">
							{fields.map(([label, value]) => (
								<div key={label}>
									<dt className="text-[11.5px] text-fg3">{label}</dt>
									<dd className="mt-0.5 ml-0 break-all font-mono text-[12.5px]">{value}</dd>
								</div>
							))}
						</dl>
					</CollapsibleContent>
				</Collapsible>
			)}
			{buildError !== null && (
				<PartialError title="Couldn’t load build details" error={buildError} onRetry={buildQuery.refetch} />
			)}
			<ConfirmDialog
				open={confirmingCancel}
				title={`Cancel ${depTag(deployment)}?`}
				description={
					job
						? "Regions that don't run it yet go back to the version they had before, if any. Regions that run it keep it."
						: "Regions where its replicas haven't all become available yet go back to the version that served them before, or stop running it if none did. Regions where they have keep it."
				}
				confirmLabel="Cancel deployment"
				pendingLabel="Canceling…"
				cancelLabel="Keep deployment"
				pending={cancel.isPending}
				onConfirm={confirmCancel}
				onClose={() => {
					setConfirmingCancel(false);
					setRollbackFinished(false);
				}}
			>
				{finished.length > 0 && (
					<FinishedRegions finished={finished} rollback={rollbackFinished} onRollback={setRollbackFinished} />
				)}
			</ConfirmDialog>
		</section>
	);
}

function FinishedRegions({
	finished,
	rollback,
	onRollback,
}: {
	finished: readonly FinishedRegion[];
	rollback: boolean;
	onRollback: (next: boolean) => void;
}) {
	const timePref = useTimePreferences();
	const checkboxId = useId();
	const restorable = finished.filter((r) => r.previous !== undefined);
	const targets = new Set(restorable.map((r) => r.previous?.id));
	const target = targets.size === 1 ? depTag(restorable[0]?.previous) : "their previous versions";
	return (
		<div className="flex flex-col gap-2.5 text-left text-[12.5px]">
			<ul aria-label="Regions that already run it" className="m-0 flex list-none flex-col gap-1 p-0">
				{finished.map(({ region, previous }) => (
					<li key={region} className="flex min-w-0 flex-wrap gap-x-2">
						<span className="font-mono text-foreground">{region}</span>
						{previous === undefined ? (
							<span className="text-fg3">First deployment here, nothing to roll back to</span>
						) : (
							<span className="text-fg2">
								previous {depTag(previous)}
								{previous.commit !== undefined && `, ${shortSha(previous.commit.sha)}`}
								{`, deployed ${formatFullTime(maybeTsMs(previous.startedAt) ?? tsMs(previous.createdAt), false, timePref)}`}
							</span>
						)}
					</li>
				))}
			</ul>
			{restorable.length > 0 && (
				<label htmlFor={checkboxId} className="flex items-center gap-2 text-foreground">
					<Checkbox id={checkboxId} checked={rollback} onCheckedChange={onRollback} />
					Also roll back {restorable.map((r) => r.region).join(", ")} to {target}
				</label>
			)}
		</div>
	);
}

export function DeploymentProgress({
	regions,
	workspaceId,
	problemCard,
	logsHref,
	regionLogsHref,
	buildLogsHref,
	canWrite,
	onCompare,
	onRollback,
}: {
	regions: RegionView[];
	workspaceId: string;
	/** The card for a region's problem, shown for each region with a problem that no deployment card covers. */
	problemCard?: (region: RegionView, problem: RegionProblem) => ReactElement | undefined;
	logsHref: string | undefined;
	/** The logs of one region's replicas. */
	regionLogsHref?: (region: string) => string | undefined;
	buildLogsHref: (buildId: string, build?: Build) => string | undefined;
	canWrite: boolean;
	/** Opens the spec of `to` compared with the spec of `from`. */
	onCompare: (from: Deployment, to: Deployment) => void;
	onRollback: (target: Deployment, current: Deployment) => void;
}) {
	const [dismissed, setDismissed] = useState<ReadonlySet<string>>(() => new Set());
	const progress = progressDeployments(regions);
	const watchOf = useDeploymentWatch([...new Set(progress.map(({ deployment }) => deployment.id))]);
	const nowMs = useNow(15_000).getTime();
	const members = progress.flatMap(({ region, deployment, previous }): RolloutMember[] => {
		const watched = watchOf(deployment.id);
		const current =
			watched.deployment !== undefined && tsMs(watched.deployment.updatedAt) >= tsMs(deployment.updatedAt)
				? watched.deployment
				: deployment;
		if (!showsRolloutCard(region, current, nowMs) || dismissed.has(current.id)) return [];
		return [{ region, deployment: current, previous, activity: watched.activity, connectionError: watched.error }];
	});
	const panels = [...Map.groupBy(members, (m) => m.deployment.id).values()].map(([first, ...rest]) => {
		if (first === undefined) return null;
		return (
			<ProgressPanel
				key={first.deployment.id}
				members={[first, ...rest]}
				workspaceId={workspaceId}
				logsHref={logsHref}
				regionLogsHref={regionLogsHref}
				buildLogsHref={buildLogsHref}
				canWrite={canWrite}
				onCompare={onCompare}
				onRollback={onRollback}
				onDismiss={() => {
					setDismissed(new Set([...dismissed, first.deployment.id]));
				}}
			/>
		);
	});
	const covered = new Set(members.map((m) => m.region.name));
	const problems = problemRegions(regions)
		.filter((region) => !covered.has(region.name))
		.flatMap((region) => {
			const problem = regionProblem(region);
			return problem === undefined ? [] : [<Fragment key={region.name}>{problemCard?.(region, problem)}</Fragment>];
		});
	return (
		<>
			{panels}
			{problems}
		</>
	);
}
