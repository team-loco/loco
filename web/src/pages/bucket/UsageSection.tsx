import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { parseAsStringLiteral, useQueryStates } from "nuqs";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";

import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { metricsQueryOptions, requestMetricsQueryOptions } from "@/hooks/useQueryMetrics";
import { formatBytes, formatCompact } from "@/lib/traffic";

import {
	USAGE_RANGES,
	USAGE_RANGE_VALUES,
	USAGE_REQUESTS_QUERY,
	formatLatency,
	hasTraffic,
	usageRows,
} from "./bucket-metrics";
import type { BucketSectionProps } from "./section-props";
import { type ChartSeries, UsageChart } from "./UsageChart";

const REQUESTS: ChartSeries[] = [
	{ key: "ok", label: "OK", color: "var(--info)" },
	{ key: "clientErrors", label: "4xx", color: "var(--warn)" },
	{ key: "serverErrors", label: "5xx", color: "var(--err)" },
];
const LATENCY: ChartSeries[] = [
	{ key: "p50", label: "p50", color: "var(--ok)" },
	{ key: "p95", label: "p95", color: "var(--info)" },
];
const TRANSFER: ChartSeries[] = [
	{ key: "bytesOut", label: "Out", color: "var(--info)" },
	{ key: "bytesIn", label: "In", color: "var(--ok)" },
];

const RANGE_PARAMS = { range: parseAsStringLiteral(USAGE_RANGE_VALUES).withDefault("7d") };

/** Requests by outcome, latency and data transfer of the bucket over a range. */
export function UsageSection({ resource, environmentId }: BucketSectionProps) {
	const [{ range }, setParams] = useQueryStates(RANGE_PARAMS, { history: "replace" });
	const { spanMs, stepMs } = USAGE_RANGES.find((r) => r.value === range) ?? USAGE_RANGES[1];
	const transport = useTransport();
	const [requests, traffic] = useQueries({
		queries: [
			metricsQueryOptions(transport, {
				workspaceId: resource.workspaceId,
				environmentId,
				resourceIds: [resource.id],
				spanMs,
				intervalSeconds: stepMs / 1000,
				...USAGE_REQUESTS_QUERY,
			}),
			requestMetricsQueryOptions(transport, {
				workspaceId: resource.workspaceId,
				environmentId,
				resourceIds: [resource.id],
				spanMs,
				intervalSeconds: stepMs / 1000,
			}),
		],
	});
	const results = [requests, traffic];
	const loading = results.some((result) => result.isLoading);
	const error = results.find((result) => result.error !== null)?.error ?? null;
	const endMs = Math.max(...results.map((result) => result.dataUpdatedAt));
	const rows = usageRows(requests.data, traffic.data, stepMs, { startMs: endMs - spanMs, endMs });
	const toggle = (
		<ToggleGroup
			variant="segmented"
			aria-label="Time range"
			value={[range]}
			onValueChange={(v: string[]) => {
				const next = USAGE_RANGES.find((r) => r.value === v[0]);
				if (next !== undefined) void setParams({ range: next.value });
			}}
		>
			{USAGE_RANGES.map((r) => (
				<ToggleGroupItem key={r.value} value={r.value} className="font-mono">
					{r.value}
				</ToggleGroupItem>
			))}
		</ToggleGroup>
	);
	return (
		<Section title="Usage" actions={toggle} card={false}>
			{error !== null ? (
				<div className="rounded-card bg-panel">
					<ErrorState
						error={error}
						what="usage"
						rpc={ObservabilityService.method.queryMetrics}
						onRetry={async () => await Promise.all(results.map(async (result) => await result.refetch()))}
					/>
				</div>
			) : loading ? (
				<Skeleton role="status" aria-label="Loading usage" className="h-[230px] w-full rounded-card" />
			) : !hasTraffic(rows) ? (
				<div className="rounded-card bg-panel">
					<EmptyState title="No traffic in this range">
						Charts fill in once something reads or writes the bucket.
					</EmptyState>
				</div>
			) : (
				<div className="grid grid-cols-1 gap-3 min-[1100px]:grid-cols-2">
					<UsageChart
						title="Requests"
						rows={rows}
						series={REQUESTS}
						kind="bars"
						range={range}
						format={formatCompact}
						className="min-[1100px]:col-span-2"
					/>
					<UsageChart title="Latency" rows={rows} series={LATENCY} kind="lines" range={range} format={formatLatency} />
					<UsageChart
						title="Data transfer"
						rows={rows}
						series={TRANSFER}
						kind="lines"
						range={range}
						format={formatBytes}
					/>
				</div>
			)}
		</Section>
	);
}
