import { PartialError } from "@/components/design/ErrorState";
import { TIME_CELL, TimeAgo } from "@/components/design/TableCells";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMutation } from "@connectrpc/connect-query";
import { RocketIcon, ScrollTextIcon, XIcon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Link } from "react-router";
import { toast } from "@/lib/toast";
import { cancelBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import { type Build, BuildStatus } from "@gen/loco/build/v1/build_pb";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { CopyButton } from "@/components/design/CopyButton";
import { DetailFact } from "@/components/design/DetailFact";
import { ImageRef } from "@/components/design/ImageRef";
import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { RowMenu } from "@/components/design/RowMenu";
import { CellText, type DataColumn, DataTable, expandColumn, useDataTable } from "@/components/design/DataTable";
import { StatusBadge } from "@/components/design/StatusBadge";
import { toastConnectError } from "@/lib/error-handler";
import { railpackStart } from "@/lib/start-command";
import { formatDateTime, formatDuration, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn, formatShortId } from "@/lib/utils";
import { logLevel } from "@/pages/observability/query";
import { MemberAvatar } from "@/pages/team/MemberAvatar";

import {
	buildImageLabel,
	buildLogSource,
	buildMessage,
	buildStarter,
	buildStatusStyle,
	buildTookMs,
	canCancelBuild,
	emptyBuildLogText,
	GITHUB_SOURCE,
} from "./builds";
import { useBuildLog } from "./useBuilds";
import { InlineCode, withCode } from "@/components/design/InlineCode";

export function BuildLog({
	build,
	workspaceId,
	className,
}: {
	build: Build;
	workspaceId: string;
	className?: string | undefined;
}) {
	// A failed build's error is at the end of its log.
	const failed = build.status === BuildStatus.FAILED;
	const log = useBuildLog(workspaceId, build.id, buildLogSource(build), failed);
	const cutStart = failed && log.truncated;
	if (log.error !== null) {
		return <PartialError title="Couldn’t load build logs" error={log.error} onRetry={log.refetch} />;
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
		<div className="flex min-h-0 flex-col gap-1.5">
			<pre
				tabIndex={0}
				className={cn(
					"m-0 flex max-h-[280px] flex-col-reverse overflow-auto rounded-lg bg-panel py-2.5 font-mono text-[12px] leading-[1.7] whitespace-pre-wrap shadow-[inset_0_0_0_1px_var(--line)] outline-none focus-visible:ring-2 focus-visible:ring-ring",
					className,
				)}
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

/** Why a build failed, was canceled or waits; nothing for any other build. */
export function BuildMessage({ build }: { build: Build }) {
	const message = buildMessage(build);
	if (message === undefined) return null;
	return (
		<div
			className={cn(
				"shrink-0 rounded-md px-2.5 py-2 text-[12.5px] [overflow-wrap:anywhere]",
				build.status === BuildStatus.FAILED ? "bg-bad-bg text-bad-fg" : "bg-panel2 text-fg2",
			)}
		>
			{message}
		</div>
	);
}

/** A build's log under its heading, with a link to the same lines on the Logs page. */
export function BuildLogSection({
	build,
	workspaceId,
	logsHref,
	className,
	logClassName,
}: {
	build: Build;
	workspaceId: string;
	logsHref: string | undefined;
	className?: string;
	logClassName?: string;
}) {
	return (
		<section className={cn("flex min-w-0 flex-col gap-2", className)}>
			<div className="flex items-baseline justify-between gap-3">
				<h3 className="m-0 text-[13px] font-normal text-fg3">Logs</h3>
				{logsHref !== undefined && (
					<Button variant="link" nativeButton={false} render={<Link to={logsHref} />}>
						Open in Logs
					</Button>
				)}
			</div>
			<BuildLog build={build} workspaceId={workspaceId} className={logClassName} />
		</section>
	);
}

function BuildImage({ build }: { build: Build }) {
	const digest = build.imageDigest ?? "";
	const label = buildImageLabel(build);
	if (digest === "") return <span className="text-fg3">{label.text}</span>;
	return (
		<span className="inline-flex max-w-full min-w-0 items-center gap-1.5">
			<ImageRef image={`${build.imageRepository}@${digest}`} />
			{label.muted && <span className="text-fg3">({label.text})</span>}
		</span>
	);
}

export function BuildFacts({ build }: { build: Build }) {
	const pref = useTimePreferences();
	const { environments } = useEnvironments();
	const origin =
		environments.find((environment) => environment.id === build.originEnvironmentId)?.slug ?? build.originEnvironmentId;
	const starter = buildStarter(build);
	const startedMs = maybeTsMs(build.startedAt);
	const took = buildTookMs(build);
	const builderKnown = railpackStart(build)?.state !== "undecided";
	return (
		<dl className="m-0 shrink-0 text-[13px]">
			<BuildFact term="Started by">{starter.name}</BuildFact>
			{starter.detail !== "" && <BuildFact term="Started from">{starter.detail}</BuildFact>}
			{startedMs !== undefined && <BuildFact term="Started">{formatDateTime(startedMs, true, false, pref)}</BuildFact>}
			{took !== undefined && <BuildFact term="Duration">{formatDuration(took, { seconds: true })}</BuildFact>}
			<BuildFact term="Origin environment">
				{origin === undefined ? "Not recorded" : <InlineCode>{origin}</InlineCode>}
			</BuildFact>
			<BuildFact term="Source">{build.sourceType === GITHUB_SOURCE ? "GitHub" : "Upload"}</BuildFact>
			{builderKnown && (
				<BuildFact term="Builder">{build.dockerfilePath === undefined ? "Railpack" : "Dockerfile"}</BuildFact>
			)}
			{build.dockerfilePath !== undefined && (
				<BuildFact term="Dockerfile path">
					<InlineCode>{build.dockerfilePath}</InlineCode>
				</BuildFact>
			)}
			<BuildFact term="Context">
				<InlineCode>{build.context === "" ? "." : build.context}</InlineCode>
			</BuildFact>
			<BuildFact term="Image">
				<BuildImage build={build} />
			</BuildFact>
			<BuildFact term="Build ID">
				<span className="flex min-w-0 items-center gap-1">
					<span className="min-w-0 font-mono text-[12px]">{build.id}</span>
					<CopyButton text={build.id} label="Copy ID" name={`Copy build ID ${formatShortId(build.id)}`} />
				</span>
			</BuildFact>
		</dl>
	);
}

function BuildFact({ term, children }: { term: string; children: ReactNode }) {
	return (
		<DetailFact term={term} labelWidth="130px">
			{children}
		</DetailFact>
	);
}

/** What a viewer can do with a build: see its deployments, or cancel it. */
export function BuildButtons({
	build,
	onShowDeployments,
	canWrite,
	onCanceled,
}: {
	build: Build;
	/** Absent when no deployment runs the build. */
	onShowDeployments: (() => void) | undefined;
	canWrite: boolean;
	onCanceled: () => void;
}) {
	const [confirming, setConfirming] = useState(false);
	const cancelable = canWrite && canCancelBuild(build.status);
	return (
		<>
			{(onShowDeployments !== undefined || cancelable) && (
				<div className="flex shrink-0 flex-wrap gap-2">
					{onShowDeployments !== undefined && (
						<Button variant="outline" size="sm" onClick={onShowDeployments}>
							<RocketIcon />
							Deployments using this build
						</Button>
					)}
					{cancelable && (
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
			)}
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
	deploymentsFor,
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
	/** Opens the deployments of a build; undefined when none runs it. */
	deploymentsFor: (buildId: string) => (() => void) | undefined;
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
					<div className="grid grid-cols-1 gap-6 pt-1 pb-5 lg:grid-cols-[minmax(0,1.7fr)_minmax(300px,1fr)] lg:pl-8">
						<div className="flex min-w-0 flex-col gap-3">
							<BuildMessage build={row.original} />
							<BuildLogSection
								build={row.original}
								workspaceId={workspaceId}
								logsHref={logsHref(row.id, row.original)}
							/>
						</div>
						<div className="flex min-w-0 flex-col gap-3">
							<BuildFacts build={row.original} />
							<BuildButtons
								build={row.original}
								onShowDeployments={deploymentsFor(row.id)}
								canWrite={canWrite}
								onCanceled={onCanceled}
							/>
						</div>
					</div>
				) : null
			}
		/>
	);
}
