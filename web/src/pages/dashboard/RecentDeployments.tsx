import { ArrowRightIcon, ChevronRightIcon, XIcon } from "lucide-react";
import { parseAsStringLiteral, useQueryState } from "nuqs";
import { useState, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { flexRender } from "@tanstack/react-table";
import {
	listDeployments,
	queryDeploymentBuckets,
} from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { DeploymentListView, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { DeploymentsFilter, type DashboardWidget, type DeploymentsWidget } from "@gen/loco/user/v1/preferences_pb";

import { useHeldReads } from "@/hooks/useHeldError";
import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn, type DataColumnMeta } from "@/components/design/DataTable";
import { DeploymentMessageCell, DeploymentWhen } from "@/components/design/DeploymentOrigin";
import { RegionChips } from "@/components/design/PlacementChips";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { DeploymentStatusBadge } from "@/components/design/StatusBadge";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { deploymentMessage } from "@/hooks/deployment-watch";
import {
	deploymentHeadline,
	deploymentRef,
	deploymentRegions,
	deploymentTrigger,
	isInFlight,
} from "@/lib/deployment-utils";
import { resourcePath, withEnv, workspacePath } from "@/lib/routes";
import { msToTimestamp } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { DeploymentActivity, halfHourLabel } from "./DeploymentActivity";
import {
	ACTIVITY_BARS,
	ALL_DEPLOYMENTS,
	HALF_HOUR_MS,
	activityBars,
	activityWindow,
	shiftBuckets,
	DEPLOYMENT_FILTERS,
	DEPLOYMENT_LOAD,
	deploymentCounts,
	filterStatuses,
} from "./deployment-rows";
import { InlineCode } from "@/components/design/InlineCode";
import { deploymentColumns, type DeploymentRow } from "@/pages/deployments/columns";

import { failuresFirst, groupRollouts, rolloutProgress, rolloutReady, rolloutStatus, type Rollout } from "./rollouts";
import { deploysParam, type DashboardScope } from "./widgets";
import { WidgetNotes } from "./WidgetNotes";

// Each poll reads DEPLOYMENT_LOAD deployments, and deploy events refetch the list as they happen.
const POLL_MS = 10_000;
const IDLE_POLL_MS = 30_000;

const DEPLOYS_VALUES = [ALL_DEPLOYMENTS, ...DEPLOYMENT_FILTERS.map((f) => f.value)];
type Filter = (typeof DEPLOYS_VALUES)[number];
// A newer server may send a filter this version does not know.
const OPENS_ON: Partial<Record<DeploymentsFilter, Filter>> = {
	[DeploymentsFilter.UNSPECIFIED]: ALL_DEPLOYMENTS,
	[DeploymentsFilter.ALL]: ALL_DEPLOYMENTS,
	[DeploymentsFilter.RUNNING]: "running",
	[DeploymentsFilter.IN_PROGRESS]: "progress",
	[DeploymentsFilter.FAILED]: "failed",
};

/** A rollout's summary row, one resource of an opened rollout, or a rollout of one resource. */
interface Row extends DeploymentRow {
	rollout?: Rollout;
	member?: boolean;
}

/** Whether the opened row's deployment is one of this rollout's. */
function isOpen(rollout: Rollout, openId: string | null): boolean {
	return rollout.deployments.some((d) => d.id === openId);
}

function rolloutRows(rollout: Rollout, openId: string | null): Row[] {
	const lead = rollout.deployments[0]!;
	if (rollout.deployments.length === 1 && !rollout.cut) return [{ deployment: lead }];
	const summary = { deployment: lead, rollout };
	if (!isOpen(rollout, openId)) return [summary];
	return [summary, ...failuresFirst(rollout.deployments).map((deployment) => ({ deployment, member: true }))];
}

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
				{lines.map((line) => (
					<div key={line}>{line}</div>
				))}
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

function rolloutColumns({
	hrefOf,
	nowMs,
	filtered,
	openId,
	onToggle,
}: {
	hrefOf: (row: Row) => string;
	nowMs: number;
	filtered: string | undefined;
	openId: string | null;
	onToggle: (rollout: Rollout) => void;
}): DataColumn<Row>[] {
	const cells: Partial<Record<string, (rollout: Rollout) => ReactNode>> = {
		status: (rollout) => {
			const status = rolloutStatus(rollout);
			const { failed } = rolloutProgress(rollout);
			const lines = isProblem(status)
				? [failed > 0 ? `${failed.toString()} failed` : "", rolloutProblem(rollout) ?? ""].filter((line) => line !== "")
				: [];
			return (
				<StatusReason lines={lines}>
					<DeploymentStatusBadge phase={status} superseded={status === DeploymentStatus.SUPERSEDED} />
				</StatusReason>
			);
		},
		resource: (rollout) => (
			<RolloutResources
				rollout={rollout}
				filtered={filtered}
				open={isOpen(rollout, openId)}
				onToggle={() => {
					onToggle(rollout);
				}}
			/>
		),
		region: (rollout) => <RegionChips regions={[...new Set(rollout.deployments.flatMap(deploymentRegions))]} />,
		deployment: (rollout) => (
			<CellText text={deploymentRef(rollout.deployments[0]!)} className="font-mono text-[12.5px]" />
		),
		message: (rollout) => <DeploymentMessageCell message={rolloutMessage(rollout)} />,
		when: (rollout) => <DeploymentWhen deployment={rolloutReady(rollout)} nowMs={nowMs} />,
	};
	// Message is off until picked; When takes the spare width when Message is off.
	const widgetMeta: Partial<Record<string, DataColumnMeta>> = {
		message: { defaultHidden: true },
		when: { grow: true },
	};
	return deploymentColumns<Row>(hrefOf, nowMs).map((column) => {
		const summary = cells[column.id];
		const single = column.cell;
		if (summary === undefined) return column;
		return {
			...column,
			...(widgetMeta[column.id] !== undefined && { meta: { ...column.meta, ...widgetMeta[column.id] } }),
			cell: (context): ReactNode => {
				const { rollout, member } = context.row.original;
				if (rollout !== undefined) return summary(rollout);
				const reason = isProblem(context.row.original.deployment.status)
					? deploymentMessage(context.row.original.deployment)
					: "";
				const shown = flexRender(single, context);
				const cell =
					column.id === "status" ? <StatusReason lines={reason === "" ? [] : [reason]}>{shown}</StatusReason> : shown;
				const indented = member === true && column.id === "resource";
				return indented ? <span className="flex min-w-0 pl-[30px]">{cell}</span> : cell;
			},
		};
	});
}

export function RecentDeployments({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: DeploymentsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const parser = parseAsStringLiteral(DEPLOYS_VALUES).withDefault(OPENS_ON[settings.filter] ?? ALL_DEPLOYMENTS);
	const [filter, setFilter] = useQueryState(deploysParam(widget.id, scope), parser.withOptions({ history: "replace" }));
	const [openId, setOpenId] = useState<string | null>(null);
	const toggle = (rollout: Rollout) => {
		setOpenId((open) => (isOpen(rollout, open) ? null : rollout.deployments[0]!.id));
	};
	const [picked, setPicked] = useState<number | null>(null);
	const pref = useTimePreferences();
	const day = activityWindow(nowMs);
	const selected = picked !== null && picked >= day.startMs ? picked : null;
	const startTime = msToTimestamp(selected ?? day.startMs);
	const endTime = selected === null ? undefined : msToTimestamp(selected + HALF_HOUR_MS);
	const listed = useQuery(
		listDeployments,
		{
			workspaceId,
			environmentId,
			startTime,
			endTime,
			pageSize: DEPLOYMENT_LOAD,
			view: DeploymentListView.SUMMARY,
			statuses: filterStatuses(filter),
		},
		{
			placeholderData: keepPreviousData,
			refetchInterval: (q) => (q.state.data?.deployments.some((d) => isInFlight(d.status)) ? POLL_MS : IDLE_POLL_MS),
		},
	);
	const pollMs = listed.data?.deployments.some((d) => isInFlight(d.status)) ? POLL_MS : IDLE_POLL_MS;
	const charted = useQuery(
		queryDeploymentBuckets,
		{
			workspaceId,
			environmentId,
			startTime: msToTimestamp(day.startMs),
			endTime: msToTimestamp(day.endMs),
			bucketCount: ACTIVITY_BARS,
		},
		{
			meta: { startMs: day.startMs },
			// Kept buckets are numbered from the start of the window they were asked for.
			placeholderData: (previous, previousQuery) => {
				const from = Number(previousQuery?.meta?.["startMs"] ?? day.startMs);
				return (
					previous && { ...previous, buckets: shiftBuckets(previous.buckets, (day.startMs - from) / HALF_HOUR_MS) }
				);
			},
			refetchInterval: pollMs,
		},
	);
	const bars = activityBars(charted.data?.buckets ?? [], day.startMs);
	const picks = charted.data?.buckets.filter(
		(b) => selected === null || b.index === (selected - day.startMs) / HALF_HOUR_MS,
	);
	const total = picks?.reduce((sum, b) => sum + b.deploymentCount, 0);
	const counts = deploymentCounts(picks?.flatMap((b) => b.statusCounts) ?? []);
	const rows = groupRollouts(listed.data?.deployments ?? [], (listed.data?.nextPageToken ?? "") !== "")
		.slice(0, settings.rows)
		.flatMap((rollout) => rolloutRows(rollout, openId));
	const error = useHeldReads([listed, charted]);
	// A failed refresh leaves the loaded rows in place.
	const nothingToShow = listed.data === undefined || rows.length === 0;
	const noRows = total === 0 && rows.length === 0;
	const quietDay = noRows && selected === null;
	const hrefOf = (row: Row) => resourcePath(orgId, workspaceId, row.deployment.resourceId, { env: envSlug });
	const table = useDataTable("dashboard-deployments", {
		columns: rolloutColumns({
			hrefOf,
			nowMs,
			filtered: DEPLOYMENT_FILTERS.find((f) => f.value === filter)?.label.toLowerCase(),
			openId,
			onToggle: toggle,
		}),
		data: rows,
		getRowId: (row) => (row.rollout === undefined ? row.deployment.id : `rollout-${row.rollout.id}`),
	});

	const toolbar = (
		<ToggleGroup
			variant="segmented"
			aria-label="Filter deployments by status"
			className="max-w-full overflow-x-auto"
			value={[filter]}
			onValueChange={(v: string[]) => {
				const next = DEPLOYS_VALUES.find((f) => f === v[0]);
				if (next !== undefined) void setFilter(next);
			}}
		>
			<ToggleGroupItem value={ALL_DEPLOYMENTS} count={total}>
				All
			</ToggleGroupItem>
			{DEPLOYMENT_FILTERS.map((o) => (
				<ToggleGroupItem
					key={o.value}
					value={o.value}
					count={total === undefined ? undefined : (counts.get(o.value) ?? 0)}
				>
					{o.label}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
	const actions = (
		<Button
			variant="outline"
			size="sm"
			nativeButton={false}
			render={<Link to={`${withEnv(workspacePath(orgId, workspaceId, "deployments"), envSlug)}&deploys=${filter}`} />}
		>
			View all
			<ArrowRightIcon />
		</Button>
	);

	return (
		<Section
			title="Deployments"
			count={total}
			meta={<WidgetNotes widget={widget} scope={scope} />}
			actions={actions}
			filters={toolbar}
		>
			{error !== null && nothingToShow ? (
				<div className="p-3">
					<PartialError
						title="Couldn’t load deployments"
						error={error}
						onRetry={async () => await Promise.all([listed.refetch(), charted.refetch()])}
					/>
				</div>
			) : quietDay ? (
				<EmptyState
					title={
						<>
							No deployments to <InlineCode>{envName}</InlineCode> in the last 24 hours
						</>
					}
				/>
			) : (
				<>
					{charted.data !== undefined && <DeploymentActivity bars={bars} selected={selected} onSelect={setPicked} />}
					{selected !== null && (
						<div className="px-3 pt-2">
							<Button
								variant="outline"
								size="sm"
								aria-label={`Show the whole day, not only ${halfHourLabel(selected, pref)}`}
								onClick={() => {
									setPicked(null);
								}}
							>
								<span className="font-mono">{halfHourLabel(selected, pref)}</span>
								<XIcon />
							</Button>
						</div>
					)}
					<DataTable
						table={table}

						label="Deployments"
						loading={listed.isPending}
						className="[--row-h:66px]"
						onRowClick={(row) => {
							const { rollout } = row.original;
							if (rollout === undefined) void navigate(hrefOf(row.original));
							else toggle(rollout);
						}}
						rowAction="navigate"
						rowClassName={(row) => cn(row.original.rollout !== undefined && "[&_[data-slot=nav-arrow]]:hidden")}
						empty={<EmptyState title="No deployments with this status." />}
					/>
				</>
			)}
		</Section>
	);
}
