import { ChevronRightIcon, HammerIcon, PlayIcon, RocketIcon, type LucideIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";
import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunTrigger } from "@gen/loco/deployment/v1/job_pb";

import { Button } from "@/components/design/Button";
import { CellText, type DataColumn } from "@/components/design/DataTable";
import {
	ActorCell,
	DEPLOYMENT_TIME_CELL,
	DeploymentActor,
	DeploymentId,
	DeploymentMessageCell,
	DeploymentRegionsCell,
	DeploymentStatusCell,
	DeploymentWhen,
} from "@/components/design/DeploymentOrigin";
import { RegionChips } from "@/components/design/PlacementChips";
import { DeploymentStatusBadge, StatusBadge } from "@/components/design/StatusBadge";
import { TimeAgo } from "@/components/design/TableCells";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { deploymentMessage } from "@/hooks/deployment-watch";
import {
	credentialLabel,
	deploymentHeadline,
	deploymentRef,
	deploymentRegions,
	deploymentTrigger,
	principalActor,
} from "@/lib/deployment-utils";
import { shortSha } from "@/lib/github-source";
import { formatDuration } from "@/lib/time";
import { cn, formatShortId } from "@/lib/utils";
import { OutcomeBadge } from "@/pages/job/OutcomeBadge";
import { runDurationMs, triggerLabel } from "@/pages/job/runs";
import { buildStatusStyle, buildTookMs } from "@/pages/resource/builds";

import { isOpen, type ActivityRow } from "./activity-rows";
import { failuresFirst, rolloutProgress, rolloutReady, rolloutStatus, type Rollout } from "./rollouts";

const NONE = <span className="text-fg3">—</span>;

const KINDS: Record<ActivityRow["kind"], { icon: LucideIcon; label: string }> = {
	deployment: { icon: RocketIcon, label: "Deployment" },
	build: { icon: HammerIcon, label: "Build" },
	run: { icon: PlayIcon, label: "Job run" },
};

/** The commit message of a deploy or push; what any other action did. */
function rolloutTitle(rollout: Rollout): string {
	const lead = rollout.deployments[0]!;
	const message = lead.commit?.message ?? "";
	const ships = deploymentTrigger(lead) === "Deploy" || deploymentTrigger(lead) === "Push";
	return ships && message !== "" ? message : deploymentHeadline(lead);
}

/** The first problem among the resources, failed ones first. */
function rolloutProblem(rollout: Rollout): string | undefined {
	return failuresFirst(rollout.deployments)
		.map(deploymentMessage)
		.find((message) => message !== "");
}

/** The first problem among the resources; the title when there is none. */
function rolloutMessage(rollout: Rollout): string {
	return rolloutProblem(rollout) ?? rolloutTitle(rollout);
}

/** What a failed or degraded status badge explains on hover, so the reason shows without the Message column. */
function StatusReason({ lines, children }: { lines: string[]; children: ReactNode }): ReactNode {
	if (lines.length === 0) return children;
	return (
		<Tooltip>
			<TooltipTrigger render={<span className="inline-flex" />}>{children}</TooltipTrigger>
			<TooltipContent>
				<div className="flex max-w-80 flex-col gap-0.5">
					{lines.map((line) => (
						<div key={line}>{line}</div>
					))}
				</div>
			</TooltipContent>
		</Tooltip>
	);
}

function isProblem(status: DeploymentStatus): boolean {
	return status === DeploymentStatus.FAILED || status === DeploymentStatus.DEGRADED;
}

/** The resources of a rollout: how many are done, or under a status filter how many are listed. */
function RolloutResources({
	rollout,
	filtered,
	open,
	onToggle,
}: {
	rollout: Rollout;
	/** The status filter's name; undefined when every status is listed. */
	filtered: string | undefined;
	open: boolean;
	onToggle: () => void;
}) {
	const { done, failed } = rolloutProgress(rollout);
	const total = `${rollout.deployments.length.toString()}${rollout.cut ? "+" : ""}`;
	return (
		<span className="flex min-w-0 items-center gap-1.5">
			<Button
				variant="ghost"
				size="icon-xs"
				aria-expanded={open}
				aria-label={`${open ? "Hide" : "Show"} the resources of ${rolloutTitle(rollout)}`}
				onClick={onToggle}
			>
				<ChevronRightIcon className={cn("transition-transform", open && "rotate-90")} />
			</Button>
			<span className="flex min-w-0 flex-col gap-px">
				<span className="truncate text-[13px] font-medium">
					{filtered === undefined ? `${done.toString()} of ${total} done` : `${total} ${filtered}`}
				</span>
				{filtered === undefined && failed > 0 && (
					<span className="truncate text-[11px] text-bad-fg">{failed.toString()} failed</span>
				)}
			</span>
		</span>
	);
}

function KindCell({ kind }: { kind: ActivityRow["kind"] }) {
	const { icon: Icon, label } = KINDS[kind];
	return (
		<span className="flex items-center text-fg2" title={label}>
			<Icon aria-hidden className="size-4" />
			<span className="sr-only">{label}</span>
		</span>
	);
}

function ResourceCell({ row, href }: { row: ActivityRow; href: string }) {
	const name =
		row.kind === "deployment"
			? row.deployment.resourceName
			: row.kind === "build"
				? row.build.resourceName
				: row.run.resourceName;
	return <CellText text={name} render={<Link to={href} />} className="text-[14px] font-medium text-foreground" />;
}

function ByCell({ row }: { row: ActivityRow }) {
	if (row.kind === "deployment") return <DeploymentActor deployment={row.deployment} />;
	if (row.kind === "build") {
		const who = row.build.requestedBy;
		if (who === undefined) return NONE;
		return <ActorCell requestedBy={who} name={principalActor(who)} method={credentialLabel(who.credentialType)} />;
	}
	const { requestedBy: who, trigger } = row.run;
	if (trigger !== JobRunTrigger.MANUAL || who === undefined)
		return <ActorCell requestedBy={undefined} name="Schedule" scheduled />;
	return <ActorCell requestedBy={who} name={principalActor(who)} method={credentialLabel(who.credentialType)} />;
}

function RefCell({ row }: { row: ActivityRow }) {
	if (row.kind === "deployment") {
		if (row.rollout !== undefined) {
			return <CellText text={deploymentRef(row.deployment)} className="font-mono text-[12.5px]" />;
		}
		return <DeploymentId deployment={row.deployment} />;
	}
	if (row.kind === "run" && row.run.deploymentId === "") return NONE;
	const text =
		row.kind === "build"
			? (row.build.gitCommit ?? "") === ""
				? formatShortId(row.build.id)
				: shortSha(row.build.gitCommit ?? "")
			: formatShortId(row.run.deploymentId);
	return <CellText text={text} className="font-mono text-[12.5px]" />;
}

function messageOf(row: ActivityRow): string {
	if (row.kind === "deployment")
		return row.rollout === undefined ? deploymentMessage(row.deployment) : rolloutMessage(row.rollout);
	return row.kind === "build" ? row.build.message : row.run.message;
}

function durationOf(row: ActivityRow, nowMs: number): number | undefined {
	if (row.kind === "build") return buildTookMs(row.build);
	return row.kind === "run" ? runDurationMs(row.run, nowMs) : undefined;
}

function StatusCell({ row }: { row: ActivityRow }) {
	if (row.kind === "build") return <StatusBadge {...buildStatusStyle(row.build.status, row.build.sourceType)} />;
	if (row.kind === "run") return <OutcomeBadge outcome={row.run.outcome} attempts={row.run.attemptCount} />;
	if (row.rollout === undefined) {
		const reason = isProblem(row.deployment.status) ? deploymentMessage(row.deployment) : "";
		return (
			<StatusReason lines={reason === "" ? [] : [reason]}>
				<DeploymentStatusCell deployment={row.deployment} />
			</StatusReason>
		);
	}
	const status = rolloutStatus(row.rollout);
	const { failed } = rolloutProgress(row.rollout);
	const lines = isProblem(status)
		? [failed > 0 ? `${failed.toString()} failed` : "", rolloutProblem(row.rollout) ?? ""].filter((line) => line !== "")
		: [];
	return (
		<StatusReason lines={lines}>
			<DeploymentStatusBadge phase={status} superseded={status === DeploymentStatus.SUPERSEDED} />
		</StatusReason>
	);
}

function WhenCell({ row, nowMs }: { row: ActivityRow; nowMs: number }) {
	if (row.kind === "deployment") {
		return (
			<DeploymentWhen
				deployment={row.rollout === undefined ? row.deployment : rolloutReady(row.rollout)}
				nowMs={nowMs}
			/>
		);
	}
	return <TimeAgo ms={row.atMs} nowMs={nowMs} />;
}

/** What the table's cells need to know about the page around them. */
export interface ActivityColumnContext {
	/** Whether builds or job runs are listed beside deployments. */
	mixed: boolean;
	nowMs: number;
	hrefOf: (row: ActivityRow) => string;
	/** The status tab's name; undefined when every status is listed. */
	filtered?: string | undefined;
	openId?: string | null;
	onToggle?: (rollout: Rollout) => void;
}

export function activityColumns({
	mixed,
	nowMs,
	hrefOf,
	filtered,
	openId = null,
	onToggle,
}: ActivityColumnContext): DataColumn<ActivityRow>[] {
	const columns: DataColumn<ActivityRow>[] = [
		{
			id: "status",
			header: "Status",
			size: 120,
			minSize: 90,
			cell: ({ row: { original: row } }) => <StatusCell row={row} />,
		},
		...(mixed
			? [
					{
						id: "kind",
						header: "Kind",
						size: 64,
						minSize: 56,
						cell: ({ row: { original: row } }) => <KindCell kind={row.kind} />,
					} satisfies DataColumn<ActivityRow>,
				]
			: []),
		{
			id: "resource",
			header: "Resource",
			size: 160,
			minSize: 90,
			meta: { primary: true },
			cell: (context) => {
				const row = context.row.original;
				if (row.kind === "deployment" && row.rollout !== undefined) {
					const { rollout } = row;
					return (
						<RolloutResources
							rollout={rollout}
							filtered={filtered}
							open={isOpen(rollout, openId)}
							onToggle={() => {
								onToggle?.(rollout);
							}}
						/>
					);
				}
				const cell = <ResourceCell row={row} href={hrefOf(row)} />;
				return row.kind === "deployment" && row.member === true ? (
					<span className="flex min-w-0 pl-[30px]">{cell}</span>
				) : (
					cell
				);
			},
		},
		{
			id: "region",
			header: "Region",
			size: 110,
			minSize: 80,
			cell: ({ row: { original: row } }) => {
				if (row.kind === "build") return NONE;
				if (row.kind === "run") return <RegionChips regions={[row.run.region]} />;
				if (row.rollout === undefined) return <DeploymentRegionsCell deployment={row.deployment} />;
				return <RegionChips regions={[...new Set(row.rollout.deployments.flatMap(deploymentRegions))]} />;
			},
		},
		{
			id: "ref",
			header: mixed ? "Ref" : "Deployment",
			size: 130,
			minSize: 90,
			cell: ({ row: { original: row } }) => <RefCell row={row} />,
		},
		{
			id: "actor",
			header: mixed ? "By" : "Deployed by",
			size: 170,
			minSize: 90,
			cell: ({ row: { original: row } }) => <ByCell row={row} />,
		},
		{
			id: "message",
			header: "Message",
			size: 90,
			minSize: 90,
			meta: { grow: true, defaultHidden: true },
			cell: ({ row: { original: row } }) => <DeploymentMessageCell message={messageOf(row)} />,
		},
		...(mixed ? extraColumns(nowMs) : []),
		{
			id: "when",
			header: "When",
			size: 80,
			minSize: 64,
			meta: { align: "end", cellClassName: DEPLOYMENT_TIME_CELL },
			cell: ({ row: { original: row } }) => <WhenCell row={row} nowMs={nowMs} />,
		},
	];
	return columns;
}

/** The columns of one kind, which the picker offers and the table starts without. */
function extraColumns(nowMs: number): DataColumn<ActivityRow>[] {
	const hidden = { defaultHidden: true } as const;
	return [
		{
			id: "commit",
			header: "Commit",
			size: 110,
			minSize: 80,
			meta: hidden,
			cell: ({ row: { original: row } }) => {
				const sha = row.kind === "build" ? (row.build.gitCommit ?? "") : "";
				return sha === "" ? NONE : <CellText text={shortSha(sha)} className="font-mono text-[12.5px]" />;
			},
		},
		{
			id: "branch",
			header: "Branch",
			size: 120,
			minSize: 80,
			meta: hidden,
			cell: ({ row: { original: row } }) => {
				const branch = row.kind === "build" ? (row.build.gitBranch ?? "") : "";
				return branch === "" ? NONE : <CellText text={branch} className="font-mono text-[12.5px]" />;
			},
		},
		{
			id: "trigger",
			header: "Trigger",
			size: 140,
			minSize: 90,
			meta: hidden,
			cell: ({ row: { original: row } }) => {
				if (row.kind === "build") return NONE;
				return (
					<CellText
						text={row.kind === "run" ? triggerLabel(row.run) : deploymentTrigger(row.deployment)}
						className="text-[13px]"
					/>
				);
			},
		},
		{
			id: "duration",
			header: "Duration",
			size: 100,
			minSize: 72,
			meta: hidden,
			cell: ({ row: { original: row } }) => {
				const ms = durationOf(row, nowMs);
				return ms === undefined ? (
					NONE
				) : (
					<span className="font-mono text-[12.5px]">{formatDuration(ms, { seconds: true })}</span>
				);
			},
		},
	];
}
