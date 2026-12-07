import type { ConnectError } from "@connectrpc/connect";
import type { Cluster, ClusterFreshness } from "@gen/loco/cluster/v1/cluster_pb";
import type { ReactNode } from "react";
import { ChevronRightIcon } from "lucide-react";
import { Link, useNavigate } from "react-router";

import { Badge } from "@/components/design/Badge";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { useNow } from "@/hooks/useNow";
import { getErrorMessage } from "@/lib/error-handler";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { formatFullTime, formatRelative, maybeTsMs } from "@/lib/time";
import { CONTROL_PLANE, type ClusterState, ROLE_LABEL, agentBehind, clusterPath } from "@/lib/system";

import { CapacityCell } from "./Capacity";
import { ClusterRowMenu } from "./ClusterActions";
import { ClusterStateBadge, SystemTime } from "./shared";
import { useTelemetryFreshness } from "./useTelemetryFreshness";

const NOW_TICK_MS = 60_000;

export interface ClusterRow {
	cluster: Cluster;
	state: ClusterState;
}

/** How long ago Loco last stored telemetry from a cluster, marked stale past a few collection intervals. */
export function LastTelemetry({
	freshness,
	error,
}: {
	freshness: ClusterFreshness | undefined;
	error: ConnectError | null;
}) {
	const now = useNow(NOW_TICK_MS).getTime();
	const pref = useTimePreferences();
	if (error !== null) {
		return (
			<span className="text-bad-fg" title={getErrorMessage(error)}>
				Unavailable
			</span>
		);
	}
	const ms = maybeTsMs(freshness?.lastReceivedAt);
	if (freshness === undefined) return <span className="text-fg3">—</span>;
	if (ms === undefined) return <span className="text-fg3">Never</span>;
	return (
		<span className="flex min-w-0 items-center gap-2">
			<time dateTime={new Date(ms).toISOString()} title={formatFullTime(ms, false, pref)} className="text-[13px]">
				{formatRelative(ms, now, { past: true })}
			</time>
			{freshness.stale && (
				<Badge tone="warn" size="sm">
					Stale
				</Badge>
			)}
		</span>
	);
}

/** The control plane, listed above the worker clusters; it opens its own read-only page. */
export function ControlPlaneEntry() {
	const freshness = useTelemetryFreshness();
	return (
		<Link
			to={clusterPath(CONTROL_PLANE)}
			className="flex flex-wrap items-center gap-x-6 gap-y-1 border-b border-line px-5 py-3 text-[13.5px] hover:bg-bg2"
		>
			<span className="font-medium">Control plane</span>
			<span className="flex items-center gap-2 text-[12.5px] text-fg3">
				Last telemetry
				<LastTelemetry
					freshness={freshness.data?.clusters.find((c) => c.clusterId === CONTROL_PLANE)}
					error={freshness.error}
				/>
			</span>
			<ChevronRightIcon aria-hidden="true" className="ml-auto size-4 text-fg3" />
		</Link>
	);
}

export function AgentVersion({ cluster, apiVersion }: { cluster: Cluster; apiVersion: string }) {
	if (cluster.agentVersion === undefined) return <span className="text-fg3">None</span>;
	return (
		<span className="flex min-w-0 items-center gap-2">
			<CellText text={cluster.agentVersion} />
			{agentBehind(apiVersion, cluster.agentVersion) && (
				<Badge tone="warn" size="sm" title={`The API runs ${apiVersion}`}>
					Behind API
				</Badge>
			)}
		</span>
	);
}

function columns(
	apiVersion: string,
	canChange: boolean,
	freshness: { byCluster: ReadonlyMap<string, ClusterFreshness>; error: ConnectError | null },
): DataColumn<ClusterRow>[] {
	return [
		{
			id: "name",
			header: "Cluster",
			size: 170,
			minSize: 120,
			meta: { primary: true, fit: true, fitMax: 280 },
			cell: ({ row: { original: r } }) => <CellText text={r.cluster.name} className="font-mono text-[13px]" />,
		},
		{
			id: "state",
			header: "State",
			size: 120,
			minSize: 100,
			cell: ({ row: { original: r } }) => <ClusterStateBadge state={r.state} />,
		},
		{
			id: "headroom",
			header: "Capacity",
			size: 200,
			minSize: 170,
			cell: ({ row: { original: r } }) => <CapacityCell capacity={r.cluster.capacity} />,
		},
		{
			id: "role",
			header: "Role",
			size: 80,
			minSize: 70,
			meta: { hideOnMobile: true },
			cell: ({ row: { original: r } }) => <CellText text={ROLE_LABEL[r.cluster.role]} />,
		},
		{
			id: "agent",
			header: "Agent",
			size: 120,
			minSize: 100,
			meta: { grow: true },
			cell: ({ row: { original: r } }) => <AgentVersion cluster={r.cluster} apiVersion={apiVersion} />,
		},
		{
			id: "heartbeat",
			header: "Last heartbeat",
			size: 175,
			minSize: 165,
			meta: { hideOnMobile: true },
			cell: ({ row: { original: r } }) => <SystemTime ts={r.cluster.lastHeartbeat} />,
		},
		{
			id: "telemetry",
			header: "Last telemetry",
			size: 170,
			minSize: 150,
			meta: { hideOnMobile: true },
			cell: ({ row: { original: r } }) => (
				<LastTelemetry freshness={freshness.byCluster.get(r.cluster.id)} error={freshness.error} />
			),
		},
		...(canChange
			? [
					{
						id: "menu",
						meta: { pinEnd: true, label: "Actions" },
						cell: ({ row: { original: r } }: { row: { original: ClusterRow } }) => (
							<ClusterRowMenu cluster={r.cluster} state={r.state} />
						),
					} satisfies DataColumn<ClusterRow>,
				]
			: []),
	];
}

/** Clusters as a table; with `byRegion` each region opens its own group. */
export function ClusterTable({
	rows,
	apiVersion,
	canChange,
	byRegion = false,
	loading = false,
	empty,
	label,
}: {
	rows: ClusterRow[];
	apiVersion: string;
	canChange: boolean;
	byRegion?: boolean;
	loading?: boolean;
	empty?: ReactNode;
	label: string;
}) {
	const navigate = useNavigate();
	const freshness = useTelemetryFreshness();
	const byCluster = new Map((freshness.data?.clusters ?? []).map((c) => [c.clusterId, c]));
	const table = useDataTable("system-clusters", {
		columns: columns(apiVersion, canChange, { byCluster, error: freshness.error }),
		data: rows,
		getRowId: (r) => r.cluster.id,
	});
	return (
		<DataTable
			table={table}
			label={label}

			loading={loading}
			empty={empty}
			{...(byRegion ? { groupBy: (r: ClusterRow) => r.cluster.region } : {})}
			rowAction="navigate"
			rowLabel={(row) => `Open ${row.original.cluster.name}`}
			onRowClick={(row) => {
				void navigate(clusterPath(row.original.cluster.id));
			}}
		/>
	);
}
