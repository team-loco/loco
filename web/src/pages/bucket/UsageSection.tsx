import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { parseAsStringLiteral, useQueryStates } from "nuqs";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";

import { failedRead, retrying, useHeldError } from "@/hooks/useHeldError";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { metricsQueryOptions, requestMetricsQueryOptions } from "@/hooks/useQueryMetrics";
import { BUCKET_METRICS, formatBinary } from "@/lib/bucket";
import { formatCount } from "@/lib/format";
import { cn } from "@/lib/utils";
import { formatBytes, formatCompact } from "@/lib/traffic";

import { USAGE_RANGES, USAGE_RANGE_VALUES, formatLatency, hasUsage, usageRows } from "./bucket-metrics";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { StorageMeter } from "./StorageMeter";
import { type ChartSeries, UsageChart } from "./UsageChart";
import { useBucketStorage } from "./useBucketStorage";

const REQUESTS: ChartSeries[] = [
	{ key: "ok", label: "OK", color: "var(--info)" },
	{ key: "clientErrors", label: "4xx", color: "var(--warn)" },
	{ key: "serverErrors", label: "5xx", color: "var(--err)" },
];
const FIRST_BYTE: ChartSeries[] = [
	{ key: "p50", label: "p50", color: "var(--ok)" },
	{ key: "p95", label: "p95", color: "var(--info)" },
];
const STORED_SIZE: ChartSeries[] = [{ key: "sizeBytes", label: "Size", color: "var(--info)" }];
const STORED_OBJECTS: ChartSeries[] = [{ key: "objects", label: "Objects", color: "var(--ok)" }];
const TRANSFER: ChartSeries[] = [
	{ key: "bytesOut", label: "Out", color: "var(--info)" },
	{ key: "bytesIn", label: "In", color: "var(--ok)" },
];

interface ChartSpec {
	title: string;
	/** The read the chart draws from; a failed read replaces only its own charts. */
	source: "traffic" | "size" | "objects";
	series: ChartSeries[];
	kind: "bars" | "lines";
	format: (value: number) => string;
	className: string;
}

const CHARTS: ChartSpec[] = [
	{
		title: "Requests",
		source: "traffic",
		series: REQUESTS,
		kind: "bars",
		format: formatCompact,
		className: "min-[1100px]:col-span-2",
	},
	{
		title: "Time to first byte",
		source: "traffic",
		series: FIRST_BYTE,
		kind: "lines",
		format: formatLatency,
		className: "",
	},
	{
		title: "Data transfer (KB, MB, GB)",
		source: "traffic",
		series: TRANSFER,
		kind: "lines",
		format: formatBytes,
		className: "",
	},
	{ title: "Stored size", source: "size", series: STORED_SIZE, kind: "lines", format: formatBinary, className: "" },
	{ title: "Objects", source: "objects", series: STORED_OBJECTS, kind: "lines", format: formatCount, className: "" },
];

const requestMetricsRpc = ObservabilityService.method.queryRequestMetrics;
const metricsRpc = ObservabilityService.method.queryMetrics;

const RANGE_PARAMS = { range: parseAsStringLiteral(USAGE_RANGE_VALUES).withDefault("7d") };

/** Requests by outcome, latency and data transfer of the bucket over a range. */
export function UsageSection({ resource, environmentId }: { resource: Resource; environmentId: string }) {
	const [{ range }, setParams] = useQueryStates(RANGE_PARAMS, { history: "replace" });
	const { spanMs, stepMs } = USAGE_RANGES.find((r) => r.value === range) ?? USAGE_RANGES[1];
	const transport = useTransport();
	const storage = useBucketStorage(resource, environmentId);
	const gauge = (metricName: string) =>
		metricsQueryOptions(transport, {
			workspaceId: resource.workspaceId,
			environmentId,
			resourceIds: [resource.id],
			spanMs,
			intervalSeconds: stepMs / 1000,
			metricName,
			aggregation: "max",
		});
	const [traffic, size, objects] = useQueries({
		queries: [
			requestMetricsQueryOptions(transport, {
				workspaceId: resource.workspaceId,
				environmentId,
				resourceIds: [resource.id],
				spanMs,
				intervalSeconds: stepMs / 1000,
			}),
			gauge(BUCKET_METRICS.sizeBytes),
			gauge(BUCKET_METRICS.objects),
		],
	});
	const results = [traffic, size, objects];
	const errors = {
		traffic: useHeldError(traffic.error, retrying(traffic)),
		size: useHeldError(size.error, retrying(size)),
		objects: useHeldError(objects.error, retrying(objects)),
	};
	const loading = [traffic, size, objects].some((result) => result.isLoading && !failedRead(result));
	const endMs = Math.max(...results.map((result) => result.dataUpdatedAt));
	const rows = usageRows(traffic.data, size.data, objects.data, stepMs, { startMs: endMs - spanMs, endMs });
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
	const queries = { traffic, size, objects };
	const anyFailed = Object.values(errors).some((error) => error !== null);
	return (
		<Section title="Usage" actions={toggle} card={false}>
			<StorageMeter storage={storage} />
			{loading ? (
				<Skeleton role="status" aria-label="Loading usage" className="h-[230px] w-full rounded-card" />
			) : !anyFailed && !hasUsage(rows) ? (
				<div className="rounded-card bg-panel">
					<EmptyState title="No usage in this range" />
				</div>
			) : (
				<div className="grid grid-cols-1 gap-3 min-[1100px]:grid-cols-2">
					{CHARTS.map((chart) => {
						const query = queries[chart.source];
						const error = errors[chart.source];
						return error === null ? (
							<UsageChart
								key={chart.title}
								title={chart.title}
								rows={rows}
								series={chart.series}
								kind={chart.kind}
								range={range}
								format={chart.format}
								className={chart.className}
							/>
						) : (
							<div key={chart.title} className={cn("rounded-card bg-panel", chart.className)}>
								<ErrorState
									error={error}
									what={chart.title.toLowerCase()}
									rpc={chart.source === "traffic" ? requestMetricsRpc : metricsRpc}
									onRetry={async () => await query.refetch()}
								/>
							</div>
						);
					})}
				</div>
			)}
		</Section>
	);
}
