import { useTimePreferences } from "@/lib/useTimePreferences";
import { Undo2Icon } from "lucide-react";
import { type Deployment, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { Button } from "@/components/design/Button";
import { InlineCode } from "@/components/design/InlineCode";
import { placementIn } from "@/lib/deployment-utils";
import { formatDateTime, formatRelative, maybeTsMs, readyMs, tsMs } from "@/lib/time";
import { LogPreview } from "@/pages/observability/LogPreview";

import { NEEDS_WRITE } from "@/hooks/useMyScopes";

import { type RegionProblem, type RegionView, depTag } from "./model";

export function IncidentCard({
	problem,
	region,
	lastGood,
	workspaceId,
	environmentId,
	resourceId,
	logsHref,
	canWrite,
	onRollback,
	nowMs,
}: {
	problem: RegionProblem;
	region: RegionView;
	lastGood: Deployment | undefined;
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	/** Logs selected by the reported problem, around its timestamp. */
	logsHref: (query: string, at: number | undefined) => string | undefined;
	canWrite: boolean;
	onRollback: (target: Deployment, current: Deployment | undefined) => void;
	nowMs: number;
}) {
	const timePref = useTimePreferences();
	const current = region.current;
	const placementProblem = placementIn(current, region.name)?.problem;
	const report =
		placementProblem !== undefined &&
		problem.message === [placementProblem.message, placementProblem.detail].filter(Boolean).join(" ")
			? placementProblem
			: undefined;
	const at = maybeTsMs(report?.since) ?? maybeTsMs(region.status?.statusSince);
	const serving = region.serving;
	const deploymentFailed = report !== undefined && current?.status === DeploymentStatus.FAILED;
	const title = deploymentFailed ? "Deployment failed" : problem.title;
	const diagnostics = (report?.detail ?? "")
		.split(" · ")
		.filter(Boolean)
		.map((detail) => {
			const exit = /^exit (-?\d+)$/.exec(detail);
			if (exit !== null) return { label: "Exit code", value: exit[1] };
			const restarts = /^(\d+) restarts?$/.exec(detail);
			if (restarts !== null) return { label: "Restarts", value: restarts[1] };
			return { label: "Details", value: detail };
		});
	const goodMs = lastGood === undefined ? undefined : readyMs(lastGood);
	const servingMs = serving === undefined ? undefined : (maybeTsMs(serving.startedAt) ?? tsMs(serving.createdAt));
	const explanation = report?.message ?? problem.message;
	const query = report === undefined || report.logsQuery === "" ? `region:${region.name}` : report.logsQuery;

	return (
		<section
			aria-labelledby="incident-title"
			className="flex flex-col gap-2.5 rounded-card bg-[color-mix(in_oklch,var(--err)_6%,transparent)] px-4 py-3 ring-1 ring-err/30 ring-inset"
		>
			<div className="grid grid-cols-1 items-start gap-2.5 sm:grid-cols-[minmax(0,1fr)_auto] sm:gap-x-4">
				<div className="flex min-w-0 flex-col gap-2.5">
					<div className="flex flex-col gap-1">
						<h2 id="incident-title" className="m-0 text-[14px] font-medium">
							{title}
						</h2>
						{explanation !== "" && <p className="m-0 text-[12.5px] text-fg2">{explanation}</p>}
						{serving !== undefined && servingMs !== undefined && (
							<p className="m-0 text-[12.5px] text-fg2">
								Serving deployment <InlineCode>{depTag(serving)}</InlineCode> in <InlineCode>{region.name}</InlineCode>,
								deployed {formatRelative(servingMs, nowMs, { past: true })}
							</p>
						)}
					</div>
					<LogPreview
						label={`Last log lines in ${region.name}`}
						workspaceId={workspaceId}
						environmentId={environmentId}
						resourceId={resourceId}
						query={query}
						at={at}
						href={logsHref(query, at)}
						empty={at === undefined ? "No logs in this region in the last hour" : "No logs around this failure"}
					/>
				</div>
				<dl className="m-0 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 border-t border-line pt-2.5 text-[12px] text-fg2 sm:max-w-[280px] sm:self-center sm:border-t-0 sm:border-l sm:pt-0 sm:pl-4">
					<dt className="text-fg3">Affected regions</dt>
					<dd className="m-0 font-mono [overflow-wrap:anywhere]">{region.name}</dd>
					{diagnostics.map(({ label, value }, i) => (
						<div key={i} className="contents">
							<dt className="text-fg3">{label}</dt>
							<dd className="m-0 font-mono [overflow-wrap:anywhere] whitespace-pre-wrap">{value}</dd>
						</div>
					))}
					{at !== undefined && (
						<>
							<dt className="text-fg3">Since</dt>
							<dd className="m-0">{formatDateTime(at, false, false, timePref)}</dd>
						</>
					)}
				</dl>
			</div>
			{lastGood !== undefined && (
				<div className="flex flex-wrap items-center justify-between gap-3 border-t border-line pt-3">
					<span className="text-[13px]">
						<span className="text-fg3">Last healthy</span>{" "}
						<span className="font-mono text-[12.5px]">{depTag(lastGood)}</span>
						{goodMs !== undefined && `, deployed ${formatRelative(goodMs, nowMs, { past: true })}`}
					</span>
					<Button
						variant="outline"
						size="sm"
						disabled={!canWrite}
						title={canWrite ? undefined : NEEDS_WRITE}
						onClick={() => {
							onRollback(lastGood, current);
						}}
					>
						<Undo2Icon />
						Roll back
					</Button>
				</div>
			)}
		</section>
	);
}
