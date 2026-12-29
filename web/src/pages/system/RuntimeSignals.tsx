import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryStates } from "nuqs";

import { PartialError } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";
import { useNow } from "@/hooks/useNow";
import { useMetricQueries } from "@/hooks/useQueryMetrics";
import { useTelemetryRetention } from "@/hooks/useTelemetryRetention";
import { getErrorMessage } from "@/lib/error-handler";
import {
	HOUR_MS,
	resolveWindow,
	toWindow,
	WINDOW_PARSERS,
	windowSpan,
	windowValues,
	type TimeWindow,
} from "@/lib/obs-time";
import { BYTES_PER_MI, formatMemory } from "@/lib/quantity";
import { maybeTsMs } from "@/lib/time";
import { seriesColor } from "@/pages/observability/context";
import { MetricChart } from "@/pages/observability/MetricChart";
import { TimeRangePicker } from "@/pages/observability/Toolbar";

const SIGNALS = [
	{
		title: "CPU",
		usage: "k8s.node.cpu.usage",
		requested: "loco_pod_cpu_request_cores",
		allocatable: "k8s.node.allocatable_cpu",
		scale: 1,
		unit: " vCPU",
		format: (value: number) => `${value.toFixed(2)} vCPU`,
	},
	{
		title: "Memory",
		usage: "k8s.node.memory.working_set",
		requested: "loco_pod_memory_request_bytes",
		allocatable: "k8s.node.allocatable_memory",
		scale: 1024 ** 3,
		unit: " GiB",
		format: (value: number) => `${formatMemory(value / BYTES_PER_MI)}B`,
	},
];

function Signal({
	clusterId,
	nodeName,
	signal,
	range,
	endMs,
}: {
	clusterId: string;
	nodeName: string;
	signal: (typeof SIGNALS)[number];
	range: TimeWindow;
	endMs: number;
}) {
	const transport = useTransport();
	const { from, to } = resolveWindow(range, endMs);
	const lines = [
		{ metric: signal.usage, name: "Usage", dash: "" },
		{ metric: signal.requested, name: "Requested", dash: "3 3" },
		{ metric: signal.allocatable, name: "Allocatable", dash: "8 4" },
	];
	const results = useMetricQueries(
		transport,
		lines.map(({ metric }) => ({
			workspaceId: "",
			installation: true,
			resourceIds: [],
			environmentId: "",
			spanMs: windowSpan(range),
			endMs: range.kind === "absolute" ? range.to : undefined,
			metricName: metric,
			aggregation: "avg",
			sumPods: true,
			attributes: nodeName === "" ? { cluster: clusterId } : { cluster: clusterId, node: nodeName },
		})),
		endMs,
	);
	const series = lines.flatMap((line, index) =>
		(results[index]?.data ?? []).map((item) => ({
			key: String(index),
			name: line.name,
			color: seriesColor(index),
			dashed: line.dash !== "",
			dash: line.dash,
			limits: [],
			points: item.points.flatMap((point) => {
				const t = maybeTsMs(point.timestamp);
				return t === undefined ? [] : [{ t, v: point.value / signal.scale }];
			}),
		})),
	);
	const failed = useHeldError(
		results.find((result) => result.error !== null)?.error ?? null,
		results.some((result) => retrying(result)),
	);
	const loading = results.some((result) => result.isLoading);
	let content = (
		<MetricChart
			title={signal.title}
			series={series}
			from={from}
			to={to}
			fmt={(value) => signal.format(value * signal.scale)}
			unit={signal.unit}
			highlight={null}
			markers={[]}
			height={240}
			actions={() => []}
		/>
	);
	if (failed !== null) {
		content = (
			<PartialError
				title={`${signal.title} unavailable`}
				detail={getErrorMessage(failed, `Failed to load ${signal.title.toLowerCase()}`)}
				error={failed}
				onRetry={async () => await Promise.all(results.map(async (result) => await result.refetch()))}
			/>
		);
	} else if (loading) {
		content = <Skeleton className="h-60 w-full" />;
	} else if (series.length === 0) {
		content = <p className="m-0 flex h-60 items-center justify-center text-[12.5px] text-fg3">No data in this range</p>;
	}
	return (
		<div data-slot="node-runtime-signal" data-cluster-id={clusterId} data-node-name={nodeName} className="min-w-0 py-3">
			<h3 className="m-0 mb-2 text-[13.5px] font-medium">{signal.title}</h3>
			<div className="mb-2 flex flex-wrap gap-x-4 gap-y-1 text-[11.5px] text-fg3">
				{lines.map((line, index) => (
					<span key={line.name} className="flex items-center gap-1.5">
						<svg width="18" height="8" aria-hidden="true">
							<line
								x1="0"
								y1="4"
								x2="18"
								y2="4"
								stroke={seriesColor(index)}
								strokeWidth="2"
								strokeDasharray={line.dash}
							/>
						</svg>
						{line.name}
					</span>
				))}
			</div>
			{content}
		</div>
	);
}

export function NodeRuntimeSignals({ clusterId, nodeName }: { clusterId: string; nodeName: string }) {
	const now = useNow(60_000).getTime();
	const [params, setParams] = useQueryStates(WINDOW_PARSERS, { history: "replace" });
	const maxMs = useTelemetryRetention("metricDays", null, null);
	if (maxMs === undefined) return <Skeleton className="h-60 w-full" />;
	const hasRange = params.range !== null || params.from !== null;
	const range: TimeWindow = hasRange ? toWindow(params, maxMs) : { kind: "relative", spanMs: Math.min(HOUR_MS, maxMs) };
	return (
		<div aria-label={`Usage for ${nodeName || "all nodes"}`}>
			<div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-3">
				<span className="text-[12px] text-fg2">Usage · {nodeName || "All nodes"}</span>
				<TimeRangePicker
					range={range}
					maxMs={maxMs}
					setRange={(next) => {
						void setParams(windowValues(next));
					}}
				/>
			</div>
			<div className="grid grid-cols-1 gap-x-5 lg:grid-cols-2">
				{SIGNALS.map((signal) => (
					<Signal
						key={signal.title}
						clusterId={clusterId}
						nodeName={nodeName}
						signal={signal}
						range={range}
						endMs={now}
					/>
				))}
			</div>
		</div>
	);
}
