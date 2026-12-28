import { FactChips } from "@/components/design/FactChips";
import { InlineCode } from "@/components/design/InlineCode";
import { problemFacts } from "@/lib/facts";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import type { ReactNode } from "react";

import { Badge, type BadgeTone } from "@/components/design/Badge";
import { CopyId } from "@/components/design/CopyId";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { useNow } from "@/hooks/useNow";
import { deploymentProblem, placementIn } from "@/lib/deployment-utils";
import { maybeTsMs } from "@/lib/time";
import { cn, formatShortId } from "@/lib/utils";
import { LogPreview } from "@/pages/observability/LogPreview";

import {
	groupReplicas,
	problemLogsHref,
	PROBLEM_REASONS,
	replicaState,
	stoppingCountdown,
} from "./deployment-progress";
import { depTag } from "./model";
import { restartCount } from "./replicas";

/** A deadline as "10-minute" or "90-second". */
function deadlineLabel(seconds: number): string {
	return seconds % 60 === 0 ? `${(seconds / 60).toString()}-minute` : `${seconds.toString()}-second`;
}

/** The note after a deployment's problem: what Loco does next. */
function problemNote(deployment: Deployment, reason: string, deployTimeoutSeconds: number | undefined): string {
	switch (deployment.status) {
		case DeploymentStatus.FAILED:
			return reason === "build_failed" ? "Nothing was deployed." : "";
		case DeploymentStatus.RUNNING:
		case DeploymentStatus.DEGRADED:
			return "The deployment stays running. This clears once its replicas stop restarting.";
		case DeploymentStatus.BUILDING:
		case DeploymentStatus.DEPLOYING:
			return deployTimeoutSeconds === undefined || deployTimeoutSeconds <= 0
				? "Loco keeps retrying until the rollout deadline."
				: `Loco keeps retrying until the ${deadlineLabel(deployTimeoutSeconds)} rollout deadline.`;
		case DeploymentStatus.CANCELED:
		case DeploymentStatus.SUPERSEDED:
		case DeploymentStatus.UNSPECIFIED:
			return "";
	}
}

export function ProblemBanner({
	deployment,
	workspaceId,
	logsHref,
	serving,
	deployTimeoutSeconds,
}: {
	deployment: Deployment;
	workspaceId: string;
	logsHref: string | undefined;
	serving: { deployment: Deployment; readyReplicas: number } | undefined;
	deployTimeoutSeconds: number | undefined;
}) {
	const problem = deploymentProblem(deployment);
	if (problem === undefined) return null;
	const reason = PROBLEM_REASONS[problem.reason];
	const note = problemNote(deployment, problem.reason, deployTimeoutSeconds);
	const servingNote =
		serving === undefined
			? ""
			: `${depTag(serving.deployment)} is still serving on ${serving.readyReplicas.toString()} ${serving.readyReplicas === 1 ? "replica" : "replicas"}.`;
	const sub = [reason === undefined ? "" : problem.message, note, servingNote].filter((part) => part !== "").join(" ");
	return (
		<div role="alert" className="flex flex-col gap-2.5">
			<div className="flex min-w-0 flex-col gap-1">
				<span className="text-[14px] font-[550]">{reason ?? problem.message}</span>
				{sub !== "" && <span className="text-[13px] text-fg3">{sub}</span>}
				<span className="flex flex-wrap items-center gap-x-2 gap-y-1">
					{problem.detail !== "" && <InlineCode className="whitespace-pre-wrap">{problem.detail}</InlineCode>}
					<FactChips facts={problemFacts(problem.facts)} />
				</span>
			</div>
			{/* A failed build's lines are in the card's Build log step. */}
			{problem.reason !== "build_failed" && (
				<LogPreview
					label="Last log lines"
					workspaceId={workspaceId}
					environmentId={deployment.environmentId}
					resourceIds={[deployment.resourceId]}
					query={problem.logsQuery}
					at={maybeTsMs(problem.since)}
					href={problemLogsHref(logsHref, deployment)}
					empty="No logs around this problem"
				/>
			)}
		</div>
	);
}

/** Groups with more replicas than this list the first ones and summarise the rest. */
const LISTED_REPLICAS = 8;

const CELL_TONE: Record<BadgeTone, string> = {
	ok: "bg-ok-glyph",
	info: "bg-info",
	warn: "bg-warn",
	bad: "bg-bad-fg",
	neutral: "bg-line2",
	muted: "bg-line2",
	pill: "bg-line2",
};

/** A region's replicas by version; `action` sits beside the first group's heading. */
export function ReplicaGroups({
	deployment,
	region,
	action,
}: {
	deployment: Deployment;
	region: string;
	action: ReactNode;
}) {
	const placement = placementIn(deployment, region);
	const replicas = placement?.replicas ?? [];
	const now = useNow(replicas.some((r) => r.state === "Stopping") ? 1000 : undefined).getTime();
	const groups = groupReplicas(replicas, placement?.currentRevision ?? 0n, deployment.id).filter(
		(group, i) => i === 0 || group.replicas.length > 0,
	);
	// Version headings tell two versions apart; a lone version has nothing to be told apart from.
	const versioned = groups.length > 1;
	return (
		<div className="grid min-w-0 gap-3">
			{groups.map((group, i) => {
				const heading = versioned ? (
					<h3 className="m-0 text-[12px] font-medium text-fg3">{group.label}</h3>
				) : group.replicas.length === 0 ? (
					<span className="text-[12px] text-fg3">No replicas</span>
				) : null;
				return (
					<section key={group.label} aria-label={versioned ? group.label : "Replicas"}>
						{(heading !== null || (i === 0 && Boolean(action))) && (
							<div className="mb-1.5 flex items-center justify-between gap-3">
								{heading}
								{i === 0 && action}
							</div>
						)}
						{group.replicas.length > LISTED_REPLICAS && (
							<div className="mb-1.5 flex flex-col gap-1.5">
								<ul
									aria-label={versioned ? `${group.label} replica states` : "Replica states"}
									className="m-0 flex list-none flex-wrap gap-1 p-0"
								>
									{group.replicas.map((replica) => {
										const state = replicaState(replica.state);
										return (
											<li
												key={replica.uid}
												title={`${replica.name}: ${state.label}`}
												className={cn("size-2.5 rounded-[2px]", CELL_TONE[state.tone])}
											>
												<span className="sr-only">{`${replica.name}: ${state.label}`}</span>
											</li>
										);
									})}
								</ul>
							</div>
						)}
						<ul className="m-0 list-none divide-y divide-line2 p-0">
							{group.replicas.length === 0 && versioned && <li className="py-1.5 text-[12px] text-fg3">No replicas</li>}
							{group.replicas.slice(0, LISTED_REPLICAS).map((replica) => {
								const state = replicaState(replica.state);
								const countdown = stoppingCountdown(replica, now);
								return (
									<li
										key={replica.uid}
										className={cn("flex min-w-0 flex-col gap-1.5 py-2", replica.state === "Stopped" && "opacity-50")}
									>
										<div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
											<span className="min-w-0 break-all font-mono text-[12px]">{replica.name}</span>
											{replica.deploymentId !== "" && (
												<CopyId value={replica.deploymentId} className="font-mono text-[11px] text-fg3">
													Deployment {formatShortId(replica.deploymentId)}
												</CopyId>
											)}
											<span className="min-w-0 break-all font-mono text-[11px] text-fg3">
												{replica.node || "Node pending"}
											</span>
											<Badge size="sm" tone={state.tone}>
												{replica.state === "Stopping" && <StatusGlyph glyph="spin" className="size-3 text-warn" />}
												{state.label}
											</Badge>
											{replica.restarts > 0 && (
												<Badge size="sm" tone="muted">
													{restartCount(replica)}
												</Badge>
											)}
											{countdown !== undefined && (
												<span className="font-mono text-[11px] text-fg3">{countdown.seconds}s left</span>
											)}
										</div>
										{replica.detail !== "" && (
											<p className="m-0 whitespace-pre-wrap text-[12px] text-fg2 [overflow-wrap:anywhere]">
												{replica.detail}
											</p>
										)}
									</li>
								);
							})}
							{group.replicas.length > LISTED_REPLICAS && (
								<li className="py-1.5 text-[12px] text-fg3">
									{`+${(group.replicas.length - LISTED_REPLICAS).toString()} more`}
								</li>
							)}
						</ul>
					</section>
				);
			})}
		</div>
	);
}
