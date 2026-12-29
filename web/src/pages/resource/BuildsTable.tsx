import { PartialError } from "@/components/design/ErrorState";
import { TIME_CELL, TimeAgo } from "@/components/design/TableCells";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMutation } from "@connectrpc/connect-query";
import { RocketIcon, ScrollTextIcon, XIcon } from "lucide-react";
import { Fragment, type ReactNode, useState } from "react";
import { Link } from "react-router";
import { toast } from "@/lib/toast";
import { cancelBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { type Build, BuildStatus } from "@gen/loco/build/v1/build_pb";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { CopyButton } from "@/components/design/CopyButton";
import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { RowMenu } from "@/components/design/RowMenu";
import { CellText, type DataColumn, DataTable, expandColumn, useDataTable } from "@/components/design/DataTable";
import { StatusBadge } from "@/components/design/StatusBadge";
import { toastConnectError } from "@/lib/error-handler";
import { railpackStart } from "@/lib/start-command";
import { formatDuration, maybeTsMs } from "@/lib/time";
import { cn, formatShortId } from "@/lib/utils";
import { logLevel } from "@/pages/observability/query";
import { MemberAvatar } from "@/pages/team/MemberAvatar";

import {
	buildImageDigest,
	buildImageLabel,
	buildLogSource,
	buildMessage,
	buildStarter,
	buildStatusStyle,
	buildTookMs,
	canCancelBuild,
	emptyBuildLogText,
} from "./builds";
import { useBuildLog } from "./useBuilds";
import { withCode } from "@/components/design/InlineCode";
import { getErrorMessage } from "@/lib/error-handler";

export interface BuildDeploymentLink {
	tag: string;
	onOpen: () => void;
}

export function BuildLog({ build, workspaceId }: { build: Build; workspaceId: string }) {
	// A failed build's error is at the end of its log.
	const failed = build.status === BuildStatus.FAILED;
	const log = useBuildLog(workspaceId, build.id, buildLogSource(build), failed);
	const cutStart = failed && log.truncated;
	if (log.error !== null) {
		return (
			<PartialError
				title="Couldn’t load build logs"
				detail={getErrorMessage(log.error)}
				error={log.error}
				onRetry={log.refetch}
			/>
		);
	}
	if (log.entries.length === 0) {
		return (
			<div
				aria-busy={log.isLoading}
				className="rounded-lg bg-panel px-4 py-4 font-mono text-[12.5px] text-fg3 shadow-[inset_0_0_0_1px_var(--line)]"
			>
				{log.isLoading ? "Loading logs…" : emptyBuildLogText(build.status, build.sourceType)}
			</div>
		);
	}
	return (
		<div className="flex flex-col gap-1.5">
			<pre
				tabIndex={0}
				className="m-0 flex max-h-[280px] flex-col-reverse overflow-auto rounded-lg bg-panel py-2.5 font-mono text-[12px] leading-[1.7] whitespace-pre-wrap shadow-[inset_0_0_0_1px_var(--line)] outline-none focus-visible:ring-2 focus-visible:ring-ring"
			>
				<span className="block">
					{log.entries.map((entry, i) => {
						const level = logLevel(entry.level);
						return (
							<span
								key={`${String(entry.timestamp?.seconds ?? "")}:${String(entry.timestamp?.nanos ?? "")}:${i.toString()}`}
								className={cn(
									"grid grid-cols-[40px_minmax(0,1fr)] gap-2.5 pr-3 [overflow-wrap:anywhere]",
									level === "error" && "bg-bad-bg text-bad-fg",
									level === "warn" && "text-warn-fg",
								)}
							>
								<span aria-hidden className="text-right text-fg3 select-none">
									{cutStart ? "" : i + 1}
								</span>
								<span className="min-w-0">{entry.body}</span>
							</span>
						);
					})}
				</span>
			</pre>
			{log.truncated && (
				<span className="text-[12px] text-fg3">
					{cutStart
						? `Showing the last ${log.entries.length.toString()} lines. Earlier lines are left out. Open in Logs for the rest.`
						: `Showing the first ${log.entries.length.toString()} lines. Open in Logs for the rest.`}
				</span>
			)}
		</div>
	);
}

export function BuildDetail({
	build,
	workspaceId,
	deployment,
	logsHref,
	canWrite,
	onCanceled,
}: {
	build: Build;
	workspaceId: string;
	deployment: BuildDeploymentLink | undefined;
	logsHref: string | undefined;
	canWrite: boolean;
	onCanceled: () => void;
}) {
	const [confirming, setConfirming] = useState(false);
	const { environments } = useEnvironments();
	const origin =
		environments.find((environment) => environment.id === build.originEnvironmentId)?.slug ??
		build.originEnvironmentId ??
		"Not recorded";
	const message = buildMessage(build);
	const starter = buildStarter(build);
	const facts: [string, string][] = [
		["Build ID", build.id],
		["Started by", starter.name],
		...(starter.detail === "" ? [] : [["Started from", starter.detail] as [string, string]]),
		["Origin environment", origin],
		...(railpackStart(build)?.state === "undecided"
			? []
			: [["Builder", build.dockerfilePath === undefined ? "Railpack" : "Dockerfile"] as [string, string]]),
		...(build.dockerfilePath === undefined ? [] : [["Dockerfile path", build.dockerfilePath] as [string, string]]),
		["Context", build.context === "" ? "." : build.context],
		["Source", build.sourceType],
		["Image digest", buildImageDigest(build)],
	];
	return (
		<>
			<div className="grid grid-cols-1 gap-6 pt-1 pb-5 lg:grid-cols-[minmax(0,1.7fr)_minmax(260px,1fr)] lg:pl-8">
				<div className="flex min-w-0 flex-col gap-2">
					{message !== undefined && (
						<div
							className={cn(
								"rounded-md px-2.5 py-2 text-[12.5px]",
								build.status === BuildStatus.FAILED ? "bg-bad-bg text-bad-fg" : "bg-panel2 text-fg2",
							)}
						>
							{message}
						</div>
					)}
					<BuildLog build={build} workspaceId={workspaceId} />
				</div>
				<div className="flex min-w-0 flex-col gap-3.5">
					<dl className="m-0 grid grid-cols-[90px_minmax(0,1fr)] gap-x-3 gap-y-[7px] text-[12.5px]">
						{facts.map(([k, v]) => (
							<Fragment key={k}>
								<dt className="text-fg3">{k}</dt>
								<dd className="m-0 font-mono text-[12px] [overflow-wrap:anywhere]">{v}</dd>
							</Fragment>
						))}
					</dl>
					<div className="flex flex-wrap gap-2">
						{deployment !== undefined && (
							<Button variant="outline" size="sm" onClick={deployment.onOpen}>
								<RocketIcon />
								Deployment <span className="font-mono">{deployment.tag}</span>
							</Button>
						)}
						{logsHref !== undefined && (
							<Button variant="outline" size="sm" nativeButton={false} render={<Link to={logsHref} />}>
								<ScrollTextIcon />
								Open in Logs
							</Button>
						)}
						<CopyButton text={build.id} label="Copy ID" name={`Copy build ID ${formatShortId(build.id)}`} />
						{canWrite && canCancelBuild(build.status) && (
							<Button
								variant="destructive-outline"
								size="sm"
								onClick={() => {
									setConfirming(true);
								}}
							>
								<XIcon />
								Cancel build
							</Button>
						)}
					</div>
				</div>
			</div>
			<CancelBuildDialog
				build={build}
				open={confirming}
				onClose={() => {
					setConfirming(false);
				}}
				onCanceled={onCanceled}
			/>
		</>
	);
}

function CancelBuildDialog({
	build,
	open,
	onClose,
	onCanceled,
}: {
	build: Build;
	open: boolean;
	onClose: () => void;
	onCanceled: () => void;
}) {
	const cancel = useMutation(cancelBuild);
	const short = formatShortId(build.id);
	const confirmCancel = () => {
		cancel.mutate(
			{ buildId: build.id },
			{
				onSuccess: () => {
					toast.success(withCode`Canceled build ${short}`);
					onClose();
					onCanceled();
				},
				onError: (err) => {
					toastConnectError(err, withCode`Could not cancel build ${short}`);
				},
			},
		);
	};
	return (
		<ConfirmDialog
			open={open}
			title={`Cancel build ${short}?`}
			description="The build stops and produces no image."
			confirmLabel="Cancel build"
			pendingLabel="Canceling…"
			cancelLabel="Keep building"
			pending={cancel.isPending}
			onConfirm={confirmCancel}
			onClose={onClose}
		/>
	);
}

function BuildActions({
	build,
	onShowDeployments,
	logsHref,
	canWrite,
	onCanceled,
}: {
	build: Build;
	onShowDeployments: (buildId: string) => void;
	logsHref: string | undefined;
	canWrite: boolean;
	onCanceled: () => void;
}) {
	const [confirming, setConfirming] = useState(false);
	return (
		<>
			<RowMenu label={`Actions for build ${formatShortId(build.id)}`}>
				{logsHref !== undefined && (
					<DropdownMenuItem render={<Link to={logsHref} />}>
						<ScrollTextIcon className="text-fg3" />
						Build logs
					</DropdownMenuItem>
				)}
				{build.status === BuildStatus.SUCCEEDED && (
					<DropdownMenuItem
						onClick={() => {
							onShowDeployments(build.id);
						}}
					>
						<RocketIcon className="text-fg3" />
						Deployments using this build
					</DropdownMenuItem>
				)}
				{canWrite && canCancelBuild(build.status) && (
					<DropdownMenuItem
						variant="destructive"
						onClick={() => {
							setConfirming(true);
						}}
					>
						<XIcon />
						Cancel build
					</DropdownMenuItem>
				)}
			</RowMenu>
			<CancelBuildDialog
				build={build}
				open={confirming}
				onClose={() => {
					setConfirming(false);
				}}
				onCanceled={onCanceled}
			/>
		</>
	);
}

function buildColumns(
	nowMs: number,
	openId: string | null,
	onOpen: (id: string | null) => void,
	actions: Pick<Parameters<typeof BuildActions>[0], "canWrite" | "onCanceled" | "onShowDeployments"> & {
		logsHref: (buildId: string, build?: Build) => string | undefined;
	},
): DataColumn<Build>[] {
	return [
		expandColumn(openId, onOpen, (build) => `build ${formatShortId(build.id)}`),
		{
			id: "status",
			header: "Status",
			size: 140,
			minSize: 90,
			enableHiding: false,
			cell: ({ row: { original: build } }) => <StatusBadge {...buildStatusStyle(build.status, build.sourceType)} />,
		},
		{
			id: "build",
			header: "Build",
			size: 100,
			minSize: 80,
			enableHiding: false,
			meta: { cellClassName: "font-mono text-[12.5px]" },
			cell: ({ row: { original: build } }) => formatShortId(build.id),
		},
		{
			id: "actor",
			header: "Started by",
			size: 220,
			minSize: 90,
			cell: ({ row: { original: build } }) => {
				const requester = build.requestedBy;
				const starter = buildStarter(build);
				return (
					<span className="flex min-w-0 items-center gap-2">
						<MemberAvatar
							name={starter.name}
							email={requester?.email ?? ""}
							avatarUrl={requester?.avatarUrl ?? ""}
							className="size-5.5"
						/>
						<span className="flex min-w-0 flex-col">
							<CellText text={starter.name} />
							{starter.detail !== "" && <CellText text={starter.detail} className="text-[11.5px] text-fg3" />}
						</span>
					</span>
				);
			},
		},
		{
			id: "image",
			header: "Image",
			size: 160,
			minSize: 90,
			meta: { grow: true },
			cell: ({ row: { original: build } }) => {
				const image = buildImageLabel(build);
				return <CellText text={image.text} className={cn("font-mono text-[12px]", image.muted && "text-fg3")} />;
			},
		},
		{
			id: "took",
			header: "Took",
			size: 72,
			minSize: 72,
			meta: { align: "end", cellClassName: TIME_CELL, defaultHidden: true },
			cell: ({ row: { original: build } }) => {
				const took = buildTookMs(build);
				return took === undefined ? "—" : formatDuration(took, { seconds: true });
			},
		},
		{
			id: "time",
			header: "Time",
			size: 100,
			minSize: 72,
			meta: { align: "end", cellClassName: TIME_CELL },
			cell: ({ row: { original: build } }) => <TimeAgo ms={maybeTsMs(build.createdAt)} nowMs={nowMs} />,
		},
		{
			id: "actions",

			meta: { label: "Actions", pinEnd: true },
			enableHiding: false,
			cell: ({ row: { original: build } }) => (
				<BuildActions
					build={build}
					onShowDeployments={actions.onShowDeployments}
					logsHref={actions.logsHref(build.id, build)}
					canWrite={actions.canWrite}
					onCanceled={actions.onCanceled}
				/>
			),
		},
	];
}

export function BuildsTable({
	builds,
	workspaceId,
	nowMs,
	canWrite,
	openId,
	onOpen,
	deploymentFor,
	onShowDeployments,
	logsHref,
	onCanceled,
	emptyText,
}: {
	builds: Build[];
	workspaceId: string;
	nowMs: number;
	canWrite: boolean;
	openId: string | null;
	onOpen: (id: string | null) => void;
	deploymentFor: (buildId: string) => BuildDeploymentLink | undefined;
	onShowDeployments: (buildId: string) => void;
	logsHref: (buildId: string, build?: Build) => string | undefined;
	onCanceled: () => void;
	emptyText: ReactNode;
}) {
	const table = useDataTable("builds", {
		columns: buildColumns(nowMs, openId, onOpen, {
			canWrite,
			onCanceled,
			onShowDeployments,
			logsHref,
		}),
		data: builds,
		getRowId: (build) => build.id,
	});
	return (
		<DataTable
			table={table}
			label="Builds"

			empty={
				<div className="flex h-24 items-center justify-center text-fg3">
					<span>{emptyText}</span>
				</div>
			}
			onRowClick={(row) => {
				onOpen(openId === row.id ? null : row.id);
			}}
			renderExpanded={(row) =>
				openId === row.id ? (
					<BuildDetail
						build={row.original}
						workspaceId={workspaceId}
						deployment={deploymentFor(row.id)}
						logsHref={logsHref(row.id, row.original)}
						canWrite={canWrite}
						onCanceled={onCanceled}
					/>
				) : null
			}
		/>
	);
}
