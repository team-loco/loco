import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { ArrowRightIcon } from "lucide-react";
import { Link, useNavigate } from "react-router";
import { listCronRuns, listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { Section } from "@/components/design/Page";
import { StatusBadge } from "@/components/design/StatusBadge";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { configuredCron, describeSchedule } from "@/lib/cron";
import { nextRuns } from "@/lib/cron-times";
import { resourcePath, resourcesPath } from "@/lib/routes";
import { formatClock, formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { cn } from "@/lib/utils";
import { environmentStatus } from "@/lib/resource-status";
import { CRON_STATE_STYLE, cronSnapshot, cronState } from "@/pages/cron/state";
import { durationLabel, relativeLabel, runDurationMs } from "@/pages/cron/runs";
import { CronRunOutcome } from "@gen/loco/deployment/v1/cron_pb";

import { timelineTicks } from "./cronTimeline";
import { ALL, viewAllSearch } from "./resourceRows";

const POLL_MS = 15_000;
const MAX_CRONS = 50;
const MAX_RUNS = 200;
const FUTURE_TICKS = 110;

const TICK_CLASS = {
	ok: "bg-[color-mix(in_oklch,var(--ok)_72%,var(--bg))]",
	retry: "bg-warn",
	fail: "bg-err",
	missed: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	stopped: "bg-[color-mix(in_oklch,var(--fg)_22%,var(--bg))]",
	active: "bg-info",
	future: "h-2.5 bg-panel shadow-[inset_0_0_0_1.25px_color-mix(in_oklch,var(--fg)_35%,var(--bg))]",
} as const;

interface CronItem {
	resource: Resource;
	environmentId: string;
}

function Timeline({ item, nowMs }: { item: CronItem; nowMs: number }) {
	const pref = useTimePreferences();
	const listed = useQuery(
		listCronRuns,
		{
			resourceId: item.resource.id,
			environmentId: item.environmentId,
			region: "",
			outcomes: [],
			pageSize: MAX_RUNS,
			pageToken: "",
		},
		{ placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	const config = configuredCron(item.resource, item.environmentId);
	const paused = config?.paused === true;
	const upcoming = paused ? [] : nextRuns(config?.schedule ?? "", config?.timeZone ?? "", nowMs, FUTURE_TICKS);
	const ticks = timelineTicks(listed.data?.runs ?? [], upcoming, nowMs, (ms) => formatClock(ms, false, pref));
	return (
		<span
			role="img"
			aria-label="Runs in the last 24 hours and the schedule for the next 24"
			data-slot="cron-timeline"
			className="relative z-[2] block h-[30px] w-full bg-[linear-gradient(var(--line2),var(--line2))] bg-size-[100%_1px] bg-center bg-no-repeat"
		>
			<span
				aria-hidden="true"
				data-slot="cron-now"
				className="absolute inset-y-px left-1/2 -ml-[0.75px] w-[1.5px] rounded-[1px] bg-foreground opacity-55"
			/>
			{ticks.map((tick) => (
				<Tooltip key={tick.key}>
					<TooltipTrigger
						render={<span />}
						data-slot="cron-tick"
						className={cn(
							"absolute top-1/2 -mt-[9px] h-[18px] rounded-[1.5px]",
							tick.width === undefined ? "-ml-[2.5px] w-[5px]" : "ml-px rounded-[2px]",
							tick.kind === "future" && "-mt-[5px] h-2.5",
							tick.kind === "future" && tick.width !== undefined && "-mt-1.5 h-3",
							TICK_CLASS[tick.kind],
						)}
						style={{
							left: `${tick.left.toFixed(2)}%`,
							...(tick.width === undefined ? {} : { width: `calc(${tick.width.toFixed(2)}% - 2px)` }),
						}}
					/>
					<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">{tick.tip}</TooltipContent>
				</Tooltip>
			))}
			{paused && (
				<span className="absolute top-1/2 left-[calc(50%+10px)] -translate-y-1/2 bg-panel px-1.5 text-[12.5px] text-fg3">
					No runs while paused
				</span>
			)}
		</span>
	);
}

function lastLabel(run: CronItemRun | undefined): { text: string; bad: boolean } {
	if (run === undefined) return { text: "No runs yet", bad: false };
	if (run.outcome === CronRunOutcome.FAILED || run.outcome === CronRunOutcome.TIMED_OUT)
		return { text: run.exitCode === undefined ? "Failed" : `Failed, exit ${run.exitCode.toString()}`, bad: true };
	if (run.outcome === CronRunOutcome.SUCCEEDED)
		return { text: run.attemptCount > 1 ? "Succeeded on retry" : "Succeeded", bad: false };
	return { text: "Canceled", bad: false };
}

type CronItemRun = NonNullable<ReturnType<typeof cronSnapshot>["last"]>;

function columns(nowMs: number, pref: ReturnType<typeof useTimePreferences>): DataColumn<CronItem>[] {
	return [
		{
			id: "status",
			header: "Status",
			size: 120,
			meta: { fit: true },
			cell: ({ row }) => {
				const environment = environmentStatus(row.original.resource, row.original.environmentId);
				const snap = cronSnapshot(environment);
				const paused = configuredCron(row.original.resource, row.original.environmentId)?.paused === true;
				return <StatusBadge {...CRON_STATE_STYLE[cronState(paused, snap.active, snap.last)]} />;
			},
		},
		{
			id: "name",
			header: "Cron",
			size: 230,
			meta: { primary: true },
			cell: ({ row }) => {
				const config = configuredCron(row.original.resource, row.original.environmentId);
				const schedule = config?.schedule ?? "";
				const tz = (config?.timeZone ?? "") || "UTC";
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText text={row.original.resource.name} className="text-[14.5px] font-medium text-foreground" />
						<CellText
							text={schedule === "" ? "" : `${describeSchedule(schedule)}, ${tz}`}
							className="text-[12px] text-fg3"
						/>
					</div>
				);
			},
		},
		{
			id: "timeline",
			header: () => (
				<span className="grid w-full grid-cols-3 text-[12px]">
					<span>24h ago</span>
					<span className="text-center">now</span>
					<span className="text-right">in 24h</span>
				</span>
			),
			size: 300,
			meta: { grow: true, label: "Timeline" },
			cell: ({ row }) => <Timeline item={row.original} nowMs={nowMs} />,
		},
		{
			id: "last",
			header: "Last run",
			size: 170,
			meta: { fit: true },
			cell: ({ row }) => {
				const last = cronSnapshot(environmentStatus(row.original.resource, row.original.environmentId)).last;
				const label = lastLabel(last);
				const finished = last === undefined ? undefined : maybeTsMs(last.finishedAt);
				const took = last === undefined ? undefined : runDurationMs(last, nowMs);
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText text={label.text} className={cn("text-[13.5px]", label.bad && "text-bad-fg")} />
						<CellText
							text={
								finished === undefined
									? ""
									: `${relativeLabel(finished, nowMs)}${took === undefined ? "" : `, ${durationLabel(took)}`}`
							}
							className="font-mono text-[12px] text-fg3"
						/>
					</div>
				);
			},
		},
		{
			id: "next",
			header: "Next run",
			size: 150,
			meta: { fit: true },
			cell: ({ row }) => {
				const paused = configuredCron(row.original.resource, row.original.environmentId)?.paused === true;
				const next = cronSnapshot(environmentStatus(row.original.resource, row.original.environmentId)).nextMs;
				return (
					<div className="flex min-w-0 flex-col gap-0.5">
						<CellText
							text={paused ? "Paused" : next === undefined ? "—" : formatDateTime(next, false, false, pref)}
							className="font-mono text-[12.5px]"
						/>
						<CellText
							text={paused || next === undefined ? "" : relativeLabel(next, nowMs)}
							className="text-[12px] text-fg3"
						/>
					</div>
				);
			},
		},
	];
}

/** The cron jobs of an environment, each with its last 24 hours of runs and next 24 hours of schedule on one line. */
export function CronsSection({
	orgId,
	workspaceId,
	environmentId,
	envName,
	nowMs,
}: {
	orgId: string;
	workspaceId: string;
	environmentId: string;
	envName: string;
	nowMs: number;
}) {
	const pref = useTimePreferences();
	const navigate = useNavigate();
	const listed = useQuery(
		listWorkspaceResources,
		{
			workspaceId,
			environmentId,
			environmentScoped: true,
			type: ResourceType.CRON,
			pageSize: MAX_CRONS,
			includeTotalCount: true,
		},
		{ placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	const items: CronItem[] = (listed.data?.resources ?? []).map((resource) => ({ resource, environmentId }));
	const table = useDataTable("dashboard-crons", {
		columns: columns(nowMs, pref),
		data: items,
		getRowId: (item) => item.resource.id,
	});
	if (items.length === 0) return null;
	return (
		<Section
			title="Crons"
			count={listed.data?.totalCount ?? items.length}
			actions={
				<Button
					variant="outline"
					size="sm"
					nativeButton={false}
					render={
						<Link
							to={`${resourcesPath(orgId, workspaceId)}${viewAllSearch(envName, { query: "", status: ALL, region: ALL, type: "cron" })}`}
						/>
					}
				>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			<DataTable
				table={table}
				label="Crons"
				loading={listed.isPending}
				rowAction="navigate"
				onRowClick={(row) => {
					void navigate(resourcePath(orgId, workspaceId, row.original.resource.id, { env: envName }));
				}}
			/>
		</Section>
	);
}
