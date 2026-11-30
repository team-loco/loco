import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQuery as useTanstackQuery, useQueryClient } from "@tanstack/react-query";
import { EllipsisIcon, PauseIcon, PlayIcon, ScrollTextIcon, Settings2Icon, Trash2Icon } from "lucide-react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import type { Build } from "@gen/loco/build/v1/build_pb";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { DeploymentTrigger, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { deleteResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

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
import { ResourceStatusBadge } from "@/components/design/StatusBadge";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { NEEDS_ADMIN, NEEDS_WRITE, scopeLevel, useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { useWidth } from "@/hooks/useWidth";
import { workspaceResourcesKey, workspaceResourcesOptions } from "@/hooks/workspaceResources";
import { configuredCron } from "@/lib/cron";
import { deploymentImage, deploymentRegions, getCronSpec } from "@/lib/deployment-utils";
import { windowValues } from "@/lib/obs-time";
import { toastConnectError } from "@/lib/error-handler";
import { environmentStatus } from "@/lib/resource-status";
import { buildLogsPath, observabilityPath, resourcePath, resourcesPath, withEnv } from "@/lib/routes";
import { toast } from "@/lib/toast";
import { queryStr, quoteValue } from "@/pages/observability/query";
import { DeploymentsSection } from "@/pages/resource/DeploymentsSection";
import { RollbackDialogContent } from "@/pages/resource/Dialogs";
import { buildRegions, rollbackChoices, specChoices, type RegionView } from "@/pages/resource/model";
import { createDeployments } from "@/pages/resource/redeploy";
import { Switcher } from "@/pages/resource/ResourceHeader";
import { SpecDialogContent } from "@/pages/resource/SpecDialog";

import { CronMissed } from "./CronMissed";
import { CronRuns, RUN_PARAMS } from "./CronRuns";
import { CronRunSheet } from "./CronRunSheet";
import { CronSettingsView } from "./CronSettings";
import { CronSummary } from "./CronSummary";
import { useCronActions } from "./useCronActions";

const CLOCK_TICK_MS = 30_000;

type Modal =
	| { kind: "spec"; deploymentId: string; compareId: string | null; shown: Deployment[] }
	| { kind: "rollback"; target: Deployment; current: Deployment | undefined }
	| { kind: "delete" };

/** The page of a cron job: its schedule, runs and deployments in one environment. */
export function CronPage({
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
	const [titleWidth, measureTitle] = useWidth();
	const { resourceLevel } = useMyScopes();
	const [{ run: runId, env, tab }, setParams] = useQueryStates({
		run: RUN_PARAMS.run,
		env: parseAsString,
		tab: parseAsStringLiteral(["overview", "settings"] as const).withDefault("overview"),
	});
	const [modal, setModal] = useState<Modal | null>(null);
	const [settingsOpened, setSettingsOpened] = useState(tab === "settings");
	if (tab === "settings" && !settingsOpened) setSettingsOpened(true);
	const envId = environmentId ?? "";
	const actions = useCronActions(resource.id, envId, resource.name);
	const deploy = useMutation(createDeployment);
	const del = useMutation(deleteResource, {
		onSuccess: async () => {
			await queryClient.invalidateQueries({ queryKey: workspaceResourcesKey(transport, resource.workspaceId) });
		},
	});
	const resourcesQuery = useTanstackQuery({
		...workspaceResourcesOptions(transport, activeWorkspaceId ?? "", "workspace"),
		enabled: activeWorkspaceId !== null,
		refetchOnMount: false,
	});

	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const environment = environmentStatus(resource, environmentId);
	const config = configuredCron(resource, envId);
	const paused = config?.paused === true;
	const regions: RegionView[] = buildRegions(resource, deployments, envId, environment, currentDeployments);
	const version = [...regions.map((r) => r.current), ...deployments]
		.map((d) => (d === undefined ? undefined : getCronSpec(d)))
		.find((spec) => spec !== undefined);
	const running = regions.find((r) => r.current !== undefined)?.current ?? deployments[0];
	const runningImage = running === undefined ? "" : deploymentImage(running);
	const level = hasWs ? resourceLevel(activeOrgId, activeWorkspaceId, resource.id) : 0;
	const canWrite = level >= scopeLevel(Scope.WRITE);
	const canDelete = level >= scopeLevel(Scope.ADMIN);
	const envParam: Record<string, string> = env === null ? {} : { env };
	const logsLink = (query: string | null, range: { from: number; to: number } | null = null): string | undefined =>
		hasWs
			? observabilityPath(activeOrgId, activeWorkspaceId, "logs", {
					...envParam,
					r: [resource.slug],
					q: query,
					...(range === null ? {} : windowValues({ kind: "absolute", ...range })),
				})
			: undefined;
	const podLogsLink = (pod: string, from: number, to: number) =>
		logsLink(queryStr([{ key: "replica", value: quoteValue(pod), neg: false }], ""), { from, to });
	const buildLogsHref = (buildId: string, build?: Build) =>
		hasWs ? buildLogsPath(activeOrgId, activeWorkspaceId, buildId, build) : undefined;
	const switcher = hasWs
		? (resourcesQuery.data?.resources ?? []).map((r) => ({
				id: r.id,
				name: r.name,
				description: r.description ?? "",
				status: environmentStatus(r, environmentId)?.status,
				href: resourcePath(activeOrgId, activeWorkspaceId, r.id, { env }),
			}))
		: [];
	const regionNames = regions.map((r) => r.name);
	const specDeployments = specChoices(modal?.kind === "spec" ? modal.shown : [], [], regions);
	const rollbackOptions = (target: Deployment) => rollbackChoices(target, regions, specDeployments);

	const handleRollback = async (target: Deployment) => {
		if (!canWrite) return;
		const failures = await createDeployments(
			deploy.mutateAsync,
			resource.id,
			[{ deployment: target, regions: deploymentRegions(target) }],
			DeploymentTrigger.ROLLBACK,
		);
		setModal(null);
		await refresh();
		if (failures.length > 0) toast.error(failures.join("\n"));
		else toast.info(withCode`Rolling back ${resource.name}`);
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

	const canAct = canWrite && !actions.pending && environmentId !== undefined;
	const writeHint = canWrite ? undefined : NEEDS_WRITE;
	return (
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
							<Switcher items={switcher} currentId={resource.id} offset={titleWidth + 4} />
						</div>
						<ResourceStatusBadge status={environment?.status} />
					</div>
					{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
				</div>
				<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
					<Button
						size="sm"
						disabled={!canAct || paused}
						title={writeHint ?? (paused ? "Resume the cron job to run it" : undefined)}
						onClick={() => void actions.runNow()}
					>
						<PlayIcon />
						Run now
					</Button>
					<Button
						variant="outline"
						size="sm"
						disabled={!canAct}
						title={writeHint}
						onClick={() => void actions.setPaused(!paused)}
					>
						{paused ? <PlayIcon /> : <PauseIcon />}
						{paused ? "Resume" : "Pause"}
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
						<DropdownMenuContent align="end" className="w-auto min-w-[180px] rounded-lg p-1">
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

			{tab === "settings" && environmentId === undefined && (
				<EmptyState title="No environment">Choose an environment to edit this cron job's settings.</EmptyState>
			)}
			{environmentId !== undefined && settingsOpened && (
				<div hidden={tab !== "settings"}>
					<CronSettingsView
						resource={resource}
						environmentId={environmentId}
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
					/>
				</div>
			)}
			{tab !== "settings" && (
				<>
					{environmentId !== undefined && (
						<>
							<CronSummary
								config={config}
								version={version}
								environment={environment}
								paused={paused}
								nowMs={nowMs}
								canWrite={canWrite}
								canceling={actions.pending}
								onOpenRun={(id) => void setParams({ run: id })}
								onCancel={(id) => void actions.cancelRun(id)}
							/>
							<CronRuns resourceId={resource.id} environmentId={envId} regions={regionNames} nowMs={nowMs} />
							<CronMissed resourceId={resource.id} environmentId={envId} showRegion={regionNames.length > 1} />
						</>
					)}
					<DeploymentsSection
						resourceName={resource.name}
						environmentId={environmentId}
						nowMs={nowMs}
						resourceId={resource.id}
						workspaceId={resource.workspaceId}
						regions={regions}
						buildLogsHref={buildLogsHref}
						canWrite={canWrite}
						onRollback={(target, current) => {
							if (canWrite) setModal({ kind: "rollback", target, current });
						}}
						onViewSpec={(dep, shown) => {
							setModal({ kind: "spec", deploymentId: dep.id, compareId: null, shown: [dep, ...shown] });
						}}
						onCompareSpec={(from, to) => {
							setModal({ kind: "spec", deploymentId: from.id, compareId: to.id, shown: [from, to] });
						}}
					/>
				</>
			)}
			<CronRunSheet
				runId={runId}
				resourceId={resource.id}
				workspaceId={resource.workspaceId}
				environmentId={envId}
				nowMs={nowMs}
				canWrite={canWrite}
				canceling={actions.pending}
				logsHref={podLogsLink}
				onCancel={(id) => void actions.cancelRun(id)}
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
						options={rollbackOptions(modal.target)}
						onTarget={(target) => {
							setModal({ ...modal, target });
						}}
						pending={deploy.isPending}
						onConfirm={() => void handleRollback(modal.target)}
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
