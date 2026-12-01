import type { ConnectError } from "@connectrpc/connect";
import type { ClusterFreshness } from "@gen/loco/cluster/v1/cluster_pb";

import { ErrorCard } from "@/components/ErrorCard";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { maybeTsMs } from "@/lib/time";

import { LastTelemetry } from "../system/ClusterTable";
import { useTelemetryFreshness } from "../system/useTelemetryFreshness";

interface FreshnessRow {
	cluster: ClusterFreshness;
	name: string;
	error: ConnectError | null;
}

const columns: DataColumn<FreshnessRow>[] = [
	{
		id: "cluster",
		header: "Cluster",
		size: 240,
		minSize: 120,
		meta: { primary: true },
		cell: ({ row: { original: r } }) => <CellText text={r.name} />,
	},
	{
		id: "received",
		header: "Last telemetry",
		size: 240,
		minSize: 150,
		meta: { grow: true },
		cell: ({ row: { original: r } }) => <LastTelemetry freshness={r.cluster} error={r.error} />,
	},
];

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
	const rows = (freshness.data?.clusters ?? [])
		.filter((c) => keep(c.clusterId))
		.map((cluster) => ({ cluster, name: nameOf(cluster.clusterId), error: freshness.error }))
		.toSorted((a, b) => at(a.cluster.lastReceivedAt) - at(b.cluster.lastReceivedAt) || a.name.localeCompare(b.name));
	const table = useDataTable("system-telemetry-freshness", {
		columns,
		data: rows,
		getRowId: (r) => r.cluster.clusterId,
	});
	if (freshness.error !== null && freshness.data === undefined) {
		return <ErrorCard error={freshness.error} fallbackMessage="Failed to load telemetry times" minHeight="min-h-32" />;
	}
	return <DataTable table={table} label="Telemetry by cluster" band loading={freshness.isLoading} />;
}
