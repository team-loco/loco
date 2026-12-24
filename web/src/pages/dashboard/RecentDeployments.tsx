import { ArrowRightIcon, ChevronRightIcon } from "lucide-react";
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

import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { DEPLOYMENT_TIME_CELL } from "@/components/design/DeploymentOrigin";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { DeploymentStatusBadge } from "@/components/design/StatusBadge";
import { deploymentHeadline, deploymentRef, deploymentRegions, isInFlight } from "@/lib/deployment-utils";
import { resourcePath, withEnv, workspacePath } from "@/lib/routes";
import { formatRelative, msToTimestamp, tsMs } from "@/lib/time";
import { cn } from "@/lib/utils";

import {
	ALL_DEPLOYMENTS,
	DEPLOYMENT_FILTERS,
	DEPLOYMENT_LOAD,
	DEPLOYMENT_WINDOW_MS,
	ROLLOUT_ROWS,
	deploymentCounts,
	filterStatuses,
} from "./deployment-rows";
import { InlineCode } from "@/components/design/InlineCode";
import { deploymentColumns, type DeploymentRow } from "@/pages/deployments/columns";

import { failuresFirst, groupRollouts, rolloutProgress, rolloutStatus, type Rollout } from "./rollouts";
import type { DashboardScope } from "./widgets";

// Each poll reads DEPLOYMENT_LOAD deployments, and deploy events refetch the list as they happen.
const POLL_MS = 10_000;
const IDLE_POLL_MS = 30_000;

const DEPLOYS_VALUES = [ALL_DEPLOYMENTS, ...DEPLOYMENT_FILTERS.map((f) => f.value)];
const deploysParser = parseAsStringLiteral(DEPLOYS_VALUES)
	.withDefault(ALL_DEPLOYMENTS)
	.withOptions({ history: "replace" });

/** A rollout's summary row, one resource of an opened rollout, or a rollout of one resource. */
interface Row extends DeploymentRow {
	rollout?: Rollout;
	member?: boolean;
}

function rolloutRows(rollout: Rollout, openId: string | null): Row[] {
	const lead = rollout.deployments[0]!;
	if (rollout.deployments.length === 1 && !rollout.cut) return [{ deployment: lead }];
	const summary = { deployment: lead, rollout };
	if (rollout.id !== openId) return [summary];
	return [summary, ...failuresFirst(rollout.deployments).map((deployment) => ({ deployment, member: true }))];
}

function rolloutTitle(rollout: Rollout): string {
	const lead = rollout.deployments[0]!;
	const message = lead.commit?.message ?? "";
	return message === "" ? deploymentHeadline(lead) : message;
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
	onToggle: (id: string) => void;
}): DataColumn<Row>[] {
	const cells: Partial<Record<string, (rollout: Rollout) => ReactNode>> = {
		status: (rollout) => {
			const status = rolloutStatus(rollout);
			return <DeploymentStatusBadge phase={status} superseded={status === DeploymentStatus.SUPERSEDED} />;
		},
		resource: (rollout) => (
			<RolloutResources
				rollout={rollout}
				filtered={filtered}
				open={rollout.id === openId}
				onToggle={() => {
					onToggle(rollout.id);
				}}
			/>
		),
		region: (rollout) => (
			<CellText
				text={[...new Set(rollout.deployments.flatMap(deploymentRegions))].toSorted().join(", ")}
				className="font-mono text-[12px] text-fg2"
			/>
		),
		deployment: (rollout) => (
			<CellText text={deploymentRef(rollout.deployments[0]!)} className="font-mono text-[12.5px]" />
		),
		message: (rollout) => <CellText text={rolloutTitle(rollout)} className="text-fg2" />,
		when: (rollout) => (
			<span className={DEPLOYMENT_TIME_CELL}>
				{formatRelative(tsMs(rollout.deployments.at(-1)!.createdAt), nowMs, { past: true })}
			</span>
		),
	};
	return deploymentColumns<Row>(hrefOf, nowMs).map((column) => {
		const summary = cells[column.id];
		const single = column.cell;
		if (summary === undefined) return column;
		return {
			...column,
			cell: (context): ReactNode => {
				const { rollout } = context.row.original;
				return rollout === undefined ? flexRender(single, context) : summary(rollout);
			},
		};
	});
}

export function RecentDeployments({ scope }: { scope: DashboardScope }) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const [filter, setFilter] = useQueryState("deploys", deploysParser.withOptions({ history: "replace" }));
	const [openId, setOpenId] = useState<string | null>(null);
	const toggle = (id: string) => {
		setOpenId((open) => (open === id ? null : id));
	};
	const startTime = msToTimestamp(nowMs - DEPLOYMENT_WINDOW_MS);
	const listed = useQuery(
		listDeployments,
		{
			workspaceId,
			environmentId,
			startTime,
			pageSize: DEPLOYMENT_LOAD,
			view: DeploymentListView.SUMMARY,
			statuses: filterStatuses(filter),
		},
		{
			placeholderData: keepPreviousData,
			refetchInterval: (q) => (q.state.data?.deployments.some((d) => isInFlight(d.status)) ? POLL_MS : IDLE_POLL_MS),
		},
	);
	const counted = useQuery(
		queryDeploymentBuckets,
		{ workspaceId, environmentId, startTime, endTime: msToTimestamp(nowMs), bucketCount: 1 },
		{
			placeholderData: keepPreviousData,
			refetchInterval: listed.data?.deployments.some((d) => isInFlight(d.status)) ? POLL_MS : IDLE_POLL_MS,
		},
	);
	const bucket = counted.data?.buckets[0];
	const total = counted.data === undefined ? undefined : (bucket?.deploymentCount ?? 0);
	const counts = deploymentCounts(bucket?.statusCounts ?? []);
	const rows = groupRollouts(listed.data?.deployments ?? [], (listed.data?.nextPageToken ?? "") !== "")
		.slice(0, ROLLOUT_ROWS)
		.flatMap((rollout) => rolloutRows(rollout, openId));
	const error = listed.error ?? counted.error;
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
		<Section title="Deployments" count={total} actions={actions} filters={toolbar}>
			{error !== null ? (
				<ErrorState
					error={error}
					what="deployments"
					rpc={listDeployments}
					onRetry={async () => await Promise.all([listed.refetch(), counted.refetch()])}
				/>
			) : total === 0 && rows.length === 0 ? (
				<EmptyState
					title={
						<>
							No deployments to <InlineCode>{envName}</InlineCode> in the last 24 hours
						</>
					}
				/>
			) : (
				<DataTable
					table={table}

					label="Deployments"
					loading={listed.isPending}
					className="[--row-h:66px]"
					onRowClick={(row) => {
						const { rollout } = row.original;
						if (rollout === undefined) void navigate(hrefOf(row.original));
						else toggle(rollout.id);
					}}
					rowAction="navigate"
					rowClassName={(row) =>
						cn(
							row.original.rollout !== undefined && "[&_[data-slot=nav-arrow]]:hidden",
							row.original.member === true && "bg-bg2",
						)
					}
					empty={<EmptyState title="No deployments with this status." />}
				/>
			)}
		</Section>
	);
}
