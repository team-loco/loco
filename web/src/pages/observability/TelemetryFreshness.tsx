import type { ClusterFreshness, CollectorFreshness } from "@gen/loco/cluster/v1/cluster_pb";

import { ErrorCard } from "@/components/ErrorCard";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { maybeTsMs } from "@/lib/time";

import { SystemTime } from "../system/shared";
import { useTelemetryFreshness } from "../system/useTelemetryFreshness";

interface FreshnessRow {
	cluster: ClusterFreshness;
	name: string;
	oldest: CollectorFreshness | undefined;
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
		size: 200,
		minSize: 150,
		cell: ({ row: { original: r } }) => <SystemTime ts={r.cluster.lastReceivedAt} />,
	},
	{
		id: "collectors",
		header: "Collectors reporting",
		size: 150,
		minSize: 110,
		meta: { hideOnMobile: true },
		cell: ({ row: { original: r } }) => <CellText text={String(r.cluster.collectors.length)} />,
	},
	{
		id: "oldest",
		header: "Quietest collector",
		size: 260,
		minSize: 160,
		meta: { grow: true },
		cell: ({ row: { original: r } }) =>
			r.oldest === undefined ? (
				<span className="text-fg3">None in range</span>
			) : (
				<span className="flex min-w-0 items-center gap-2">
					<CellText text={r.oldest.pod} className="font-mono text-[12.5px]" />
					<SystemTime ts={r.oldest.lastReceivedAt} />
				</span>
			),
	},
];

/** Milliseconds of a time, or 0 for none, so clusters that sent nothing sort first. */
const at = (ts: Parameters<typeof maybeTsMs>[0]) => maybeTsMs(ts) ?? 0;

/** When Loco last stored telemetry from each cluster, quietest first, and its quietest collector in the range. */
export function TelemetryFreshness({
	from,
	to,
	clusters,
	nameOf,
}: {
	from: number;
	to: number;
	/** The cluster IDs the page's @cluster terms name; empty keeps every cluster. */
	clusters: string[];
	nameOf: (id: string) => string;
}) {
	const freshness = useTelemetryFreshness({ from, to });
	const rows = (freshness.query.data?.clusters ?? [])
		.filter((c) => clusters.length === 0 || clusters.includes(c.clusterId))
		.map((cluster) => ({
			cluster,
			name: nameOf(cluster.clusterId),
			oldest: cluster.collectors.toSorted((a, b) => at(a.lastReceivedAt) - at(b.lastReceivedAt))[0],
		}))
		.toSorted((a, b) => at(a.cluster.lastReceivedAt) - at(b.cluster.lastReceivedAt) || a.name.localeCompare(b.name));
	const table = useDataTable("system-telemetry-freshness", {
		columns,
		data: rows,
		getRowId: (r) => r.cluster.clusterId,
	});
	if (freshness.query.error !== null) {
		return (
			<ErrorCard error={freshness.query.error} fallbackMessage="Failed to load telemetry times" minHeight="min-h-32" />
		);
	}
	return <DataTable table={table} label="Telemetry by cluster" band loading={freshness.query.isLoading} />;
}
