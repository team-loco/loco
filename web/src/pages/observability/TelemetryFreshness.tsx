import type { ConnectError } from "@connectrpc/connect";
import { useQuery } from "@connectrpc/connect-query";
import { listCollectorFreshness } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import type { ClusterFreshness, CollectorFreshness } from "@gen/loco/cluster/v1/cluster_pb";
import { ServerIcon } from "lucide-react";

import { PartialError } from "@/components/design/ErrorState";
import { Badge } from "@/components/design/Badge";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { Section } from "@/components/design/Page";
import { Unavailable } from "@/components/design/Unavailable";
import { maybeTsMs } from "@/lib/time";

import { LastTelemetry } from "../system/ClusterTable";
import { POLL_MS, useTelemetryFreshness } from "../system/useTelemetryFreshness";
import { getErrorMessage } from "@/lib/error-handler";

interface FreshnessRow {
	cluster: ClusterFreshness;
	name: string;
	error: ConnectError | null;
	collectors: CollectorFreshness | undefined;
	collectorError: ConnectError | null;
}

const columns: DataColumn<FreshnessRow>[] = [
	{
		id: "cluster",
		header: "Cluster",
		size: 200,
		minSize: 120,
		meta: { primary: true },
		cell: ({ row: { original: r } }) => <CellText text={r.name} />,
	},
	{
		id: "received",
		header: "Last telemetry",
		size: 160,
		minSize: 120,
		cell: ({ row: { original: r } }) => <LastTelemetry freshness={r.cluster} error={r.error} />,
	},
	{
		id: "collectors",
		header: "Collectors",
		size: 200,
		minSize: 140,
		cell: ({ row: { original: r } }) => <CollectorCounts row={r} />,
	},
	{
		id: "quiet",
		header: "Not reporting",
		size: 280,
		minSize: 160,
		meta: { grow: true },
		cell: ({ row: { original: r } }) => <CellText text={quietNames(r.collectors)} />,
	},
];

/** How many of a cluster's collectors reported, with how many are stale or missing from a node. */
function CollectorCounts({ row }: { row: FreshnessRow }) {
	if (row.collectorError !== null) {
		return <Unavailable what="collectors" />;
	}
	const freshness = row.collectors;
	if (freshness === undefined || row.cluster.lastReceivedAt === undefined) return <span className="text-fg3">—</span>;
	return (
		<span className="flex min-w-0 items-center gap-2">
			<span className="text-[13px]">{freshness.collectorsReporting} reporting</span>
			{freshness.staleCollectorCount > 0 && (
				<Badge tone="warn" size="sm">
					{freshness.staleCollectorCount} stale
				</Badge>
			)}
			{freshness.missingNodeCount > 0 && (
				<Badge tone="bad" size="sm">
					{freshness.missingNodeCount} missing
				</Badge>
			)}
		</span>
	);
}

/** The stale collectors and the nodes missing a node collector, with a count of those the API leaves unnamed. */
function quietNames(freshness: CollectorFreshness | undefined): string {
	if (freshness === undefined) return "—";
	const names = [...freshness.staleCollectors, ...freshness.missingNodes.map((node) => `node collector on ${node}`)];
	const unnamed = freshness.staleCollectorCount + freshness.missingNodeCount - names.length;
	if (names.length === 0) return "—";
	return unnamed > 0 ? `${names.join(", ")} and ${unnamed} more` : names.join(", ");
}

/** Milliseconds of a time, or 0 for none, so clusters that sent nothing sort first. */
const at = (ts: Parameters<typeof maybeTsMs>[0]) => maybeTsMs(ts) ?? 0;

/** When Loco last stored telemetry from each cluster the page's terms keep, quietest first. */
export function TelemetryFreshness({
	keep,
	nameOf,
}: {
	keep: (clusterId: string) => boolean;
	nameOf: (clusterId: string) => string;
}) {
	const freshness = useTelemetryFreshness();
	const collectors = useQuery(listCollectorFreshness, {}, { refetchInterval: POLL_MS });
	const byCluster = new Map((collectors.data?.clusters ?? []).map((c) => [c.clusterId, c]));
	const rows = (freshness.data?.clusters ?? [])
		.filter((c) => keep(c.clusterId))
		.map((cluster) => ({
			cluster,
			name: nameOf(cluster.clusterId),
			error: freshness.error,
			collectors: byCluster.get(cluster.clusterId),
			collectorError: collectors.data === undefined ? collectors.error : null,
		}))
		.toSorted((a, b) => at(a.cluster.lastReceivedAt) - at(b.cluster.lastReceivedAt) || a.name.localeCompare(b.name));
	const table = useDataTable("system-telemetry-freshness", {
		columns,
		data: rows,
		getRowId: (r) => r.cluster.clusterId,
	});
	if (freshness.error !== null && freshness.data === undefined) {
		return (
			<PartialError
				title="Couldn’t load telemetry times"
				detail={getErrorMessage(freshness.error)}
				error={freshness.error}
				onRetry={freshness.refetch}
			/>
		);
	}
	return (
		<Section>
			<DataTable
				table={table}
				label="Telemetry by cluster"
				loading={freshness.isLoading}
				empty={<EmptyState icon={<ServerIcon />} title="No clusters match" />}
			/>
		</Section>
	);
}
