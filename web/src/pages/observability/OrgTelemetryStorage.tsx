import { useQuery } from "@connectrpc/connect-query";
import { listOrgTelemetryStorage } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import type { OrgTelemetryStorage as OrgStorage } from "@gen/loco/cluster/v1/cluster_pb";
import { DatabaseIcon } from "lucide-react";
import { Link } from "react-router";

import { PartialError } from "@/components/design/ErrorState";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { Section } from "@/components/design/Page";
import { orgPath } from "@/lib/system";
import { formatBytes } from "@/lib/traffic";
import { getErrorMessage } from "@/lib/error-handler";

const POLL_MS = 5 * 60_000;
const BYTES_CELL = "font-mono text-[12.5px]";

interface StorageRow {
	org: OrgStorage;
	unattributed: boolean;
	total: number;
	share: number;
}

function Organization({ row }: { row: StorageRow }) {
	const { org } = row;
	if (row.unattributed) return <CellText text="Unattributed, awaiting merges" className="text-fg3" />;
	if (org.orgId === "") return <CellText text="Loco and its clusters" />;
	if (org.name === "") return <CellText text={`${org.orgId} (deleted)`} className="text-fg3" />;
	return (
		<Link to={orgPath(org.orgId)} className="min-w-0 truncate text-foreground hover:underline">
			{org.name}
		</Link>
	);
}

const bytesColumn = (id: string, header: string, value: (r: StorageRow) => number): DataColumn<StorageRow> => ({
	id,
	header,
	size: 100,
	minSize: 80,
	meta: {
		align: "end",
		cellClassName: BYTES_CELL,
		hideOnMobile: id !== "total",
	},
	cell: ({ row: { original: r } }) => formatBytes(value(r)),
});

const columns: DataColumn<StorageRow>[] = [
	{
		id: "org",
		header: "Organization",
		size: 220,
		minSize: 120,
		meta: { grow: true, primary: true },
		cell: ({ row: { original: r } }) => <Organization row={r} />,
	},
	bytesColumn("logs", "Logs", (r) => Number(r.org.logBytes)),
	bytesColumn("metrics", "Metrics", (r) => Number(r.org.metricBytes)),
	bytesColumn("traces", "Traces", (r) => Number(r.org.traceBytes)),
	bytesColumn("total", "Total", (r) => r.total),
	{
		id: "share",
		header: "Share",
		size: 80,
		minSize: 70,
		meta: { align: "end", cellClassName: BYTES_CELL },
		cell: ({ row: { original: r } }) => `${(r.share * 100).toFixed(1)}%`,
	},
];

/** The organizations whose telemetry takes the most ClickHouse disk, largest first. */
export function OrgTelemetryStorage() {
	const storage = useQuery(listOrgTelemetryStorage, {}, { refetchInterval: POLL_MS });
	const disk = Number(storage.data?.totalBytes ?? 0n);
	const row = (org: OrgStorage, unattributed: boolean): StorageRow => {
		const total = Number(org.logBytes + org.metricBytes + org.traceBytes);
		return { org, unattributed, total, share: disk === 0 ? 0 : total / disk };
	};
	const left = storage.data?.unattributed;
	const unattributed = left === undefined ? [] : [row(left, true)];
	const rows = [
		...(storage.data?.orgs ?? []).map((org) => row(org, false)),
		...unattributed.filter((r) => r.total > 0),
	];
	const table = useDataTable("system-org-telemetry-storage", {
		columns,
		data: rows,
		getRowId: (r) => (r.unattributed ? "unattributed" : r.org.orgId),
	});
	if (storage.error !== null) {
		return (
			<PartialError
				title="Couldn’t load telemetry storage"
				detail={getErrorMessage(storage.error)}
				error={storage.error}
				onRetry={storage.refetch}
			/>
		);
	}
	return (
		<div className="flex flex-col gap-2">
			<p className="m-0 text-[13px] text-fg3">
				Telemetry disk by organization, largest first. Each table&apos;s disk is split by the bytes each organization
				wrote before compression, so every organization pays the table&apos;s average compression. Purged and expired
				telemetry stays unattributed until ClickHouse merges it away.
			</p>
			<Section>
				<DataTable
					table={table}
					label="Telemetry storage by organization"
					loading={storage.isPending}
					empty={<EmptyState icon={<DatabaseIcon />} title="No telemetry stored" />}
				/>
			</Section>
		</div>
	);
}
