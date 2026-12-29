import { loneSampleDot } from "@/lib/chart-dot";
import { useMemo, useState } from "react";
import type { TraceSpan } from "@gen/loco/observability/v1/observability_pb";
import { useQueries } from "@tanstack/react-query";
import { useTransport } from "@connectrpc/connect-query";
import { Area, CartesianGrid, ComposedChart, Line, ReferenceLine, XAxis, YAxis } from "recharts";
import { PartialError } from "@/components/design/ErrorState";
import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { Spinner } from "@/components/design/Spinner";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useEnvironments } from "@/hooks/useEnvironment";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { formatHourMinute, timeAxis } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { limitAxis } from "@/lib/compute-chart";
import { BYTES_PER_MI, MILLI_PER_CORE, formatCpu, formatMemory } from "@/lib/quantity";
import { trafficValue } from "@/lib/traffic";
import { cn } from "@/lib/utils";
import { REPLICA_ATTRIBUTE } from "@/lib/replica";
import { useObs } from "../context";
import type { TraceSummary } from "../traces";
import { traceBounds } from "./trace-time";
import { type InfraPoint, limitOf, networkPoints, sampleAt, valuePoints } from "./infra-series";
import { failedRead, retrying, useHeldError } from "@/hooks/useHeldError";

const WINDOWS = [
	{ value: 5, label: "±5m" },
	{ value: 10, label: "±10m" },
	{ value: 30, label: "±30m" },
	{ value: 60, label: "±1h" },
];

const METRICS = [
	{ metric: "k8s.pod.cpu.usage", aggregation: "avg", direction: "" },
	{ metric: "k8s.pod.cpu.limit.utilization", aggregation: "avg", direction: "" },
	{ metric: "k8s.pod.memory.working_set", aggregation: "avg", direction: "" },
	{ metric: "k8s.pod.memory.limit.utilization", aggregation: "avg", direction: "" },
	{ metric: "k8s.pod.network.io", aggregation: "rate", direction: "receive" },
	{ metric: "k8s.pod.network.io", aggregation: "rate", direction: "transmit" },
];
// Usage past this share of the limit marks the chart as running hot.
const HOT_SHARE = 0.85;
const AXIS_WIDTH = 72;
const PLOT_TOP = 8;
const PLOT_RIGHT = 8;
const X_AXIS_HEIGHT = 30;
const networkLabel = (point: InfraPoint | undefined) =>
	`${trafficValue(point?.value, "")} / ${trafficValue(point?.out, "")} B/s`;
const CHART_CONFIG = {
	value: { label: "Usage", color: "var(--series-0)" },
	out: { label: "Out", color: "var(--series-2)" },
};

export function Infrastructure({
	trace,
	selected,
	minutes,
	onMinutes,
}: {
	trace: TraceSummary;
	selected: TraceSpan;
	minutes: number;
	onMinutes: (minutes: number) => void;
}) {
	const timePref = useTimePreferences();
	const { workspaceId } = useObs();
	const { active } = useEnvironments();
	const transport = useTransport();
	const [hoverTime, setHoverTime] = useState<number | null>(null);
	const pod = selected.resourceAttributes[REPLICA_ATTRIBUTE] ?? "";
	const { start, end } = traceBounds(trace);
	const from = start - minutes * 60_000;
	const to = end + minutes * 60_000;
	const queries = useQueries({
		queries: METRICS.map((metric) =>
			metricsQueryOptions(transport, {
				workspaceId,
				environmentId: active?.id ?? "",
				resourceIds: [selected.resourceId],
				spanMs: to - from,
				endMs: to,
				metricName: metric.metric,
				aggregation: metric.aggregation,
				attributes: metric.direction === "" ? {} : { direction: metric.direction },
				byPod: true,
				region: selected.resourceAttributes["loco.region"] ?? "",
				enabled: pod !== "" && selected.resourceId !== "",
			}),
		),
	});
	const heldError = useHeldError(queries.find((q) => q.error !== null)?.error ?? null, queries.some(retrying));
	const [cpu, cpuShare, memory, memoryShare, incoming, outgoing] = queries.map((query) =>
		query.data?.filter((series) => series.labels[REPLICA_ATTRIBUTE] === pod),
	);
	const points = useMemo(() => {
		const id = selected.resourceId;
		const cpuPoints = valuePoints(cpu, id);
		const memoryPoints = valuePoints(memory, id);
		return {
			cpu: cpuPoints,
			cpuLimit: limitOf(cpuPoints, valuePoints(cpuShare, id)),
			memory: memoryPoints,
			memoryLimit: limitOf(memoryPoints, valuePoints(memoryShare, id)),
			network: networkPoints(incoming, outgoing, id),
		};
	}, [cpu, cpuShare, memory, memoryShare, incoming, outgoing, selected.resourceId]);
	const panels = [
		{
			title: "CPU",
			indices: [0, 1],
			color: "var(--series-0)",
			data: points.cpu,
			limit: points.cpuLimit,
			fmt: (value: number) => formatCpu(value * MILLI_PER_CORE),
		},
		{
			title: "Memory",
			indices: [2, 3],
			color: "var(--series-1)",
			data: points.memory,
			limit: points.memoryLimit,
			fmt: (value: number) => formatMemory(value / BYTES_PER_MI),
		},
		{
			title: "Network",
			indices: [4, 5],
			color: "var(--series-2)",
			data: points.network,
			limit: undefined,
			fmt: (value: number) => trafficValue(value, "B/s"),
		},
	];
	const failedPanels = panels.filter((panel) => panel.indices.some((i) => failedRead(queries[i]!)));
	const failedReads = failedPanels.flatMap((panel) => panel.indices.map((i) => queries[i]!)).filter(failedRead);
	return (
		<section aria-label="Trace infrastructure" className="flex min-w-0 flex-col gap-3 px-5 py-3">
			<div className="flex flex-wrap items-center gap-2">
				<ToggleGroup
					variant="segmented"
					aria-label="Infrastructure window"
					value={[String(minutes)]}
					onValueChange={(values) => {
						const next = WINDOWS.find((window) => String(window.value) === values[0]);
						if (next === undefined) return;
						onMinutes(next.value);
						setHoverTime(null);
					}}
				>
					{WINDOWS.map((window) => (
						<ToggleGroupItem key={window.value} value={String(window.value)}>
							{window.label}
						</ToggleGroupItem>
					))}
				</ToggleGroup>
			</div>
			{pod === "" ? (
				<p className="m-0 text-[12px] text-fg3">No replica identity was recorded for this span.</p>
			) : (
				<>
					{failedPanels.length > 0 && heldError !== null && (
						<PartialError
							title={`Couldn’t load replica metrics for ${new Intl.ListFormat("en").format(failedPanels.map((panel) => panel.title))}`}
							error={heldError}
							onRetry={async () => await Promise.all(failedReads.map(async (read) => await read.refetch()))}
						/>
					)}
					<div className="grid min-w-0 gap-4 sm:grid-cols-3">
						{panels.map((panel) => {
							const { data, limit, fmt } = panel;
							const network = panel.title === "Network";
							const sample = sampleAt(data, hoverTime ?? start);
							const peak = data.reduce<number | undefined>(
								(max, point) =>
									point.value === undefined ? max : max === undefined ? point.value : Math.max(max, point.value),
								undefined,
							);
							const axis = limit === undefined ? undefined : limitAxis(limit, peak ?? 0);
							const hot = limit !== undefined && peak !== undefined && peak > limit * HOT_SHARE;
							const failed = failedPanels.includes(panel);
							const loading = !failed && panel.indices.some((i) => queries[i]?.isLoading === true);
							return (
								<section key={panel.title} aria-label={`${panel.title} for ${pod}`} className="min-w-0">
									<div className="flex min-h-5 items-baseline gap-2">
										<h4 className="m-0 text-[12.5px] font-normal text-fg2">{panel.title}</h4>
										<output
											aria-live="off"
											aria-label={`${panel.title} at ${hoverTime === null ? "trace start" : "cursor"}`}
											className="min-w-0 truncate font-mono text-[13px] text-foreground"
										>
											{network ? networkLabel(sample) : sample?.value === undefined ? "—" : fmt(sample.value)}
											{hoverTime !== null && (
												<span className="text-[11.5px] text-fg3">{` at ${formatHourMinute(hoverTime, timePref)}`}</span>
											)}
										</output>
										{network ? (
											<span className="ml-auto inline-flex shrink-0 items-center gap-1 text-[11.5px] text-fg3">
												<i aria-hidden className="w-2 border-t-2" style={{ borderColor: panel.color }} />
												in
												<i
													aria-hidden
													className="ml-2 w-2 border-t-2 border-dashed"
													style={{ borderColor: panel.color }}
												/>
												out
											</span>
										) : (
											peak !== undefined && (
												<span className="ml-auto shrink-0 text-[11.5px] whitespace-nowrap text-fg3">
													peak <span className={cn("font-mono text-fg2", hot && "text-bad-fg")}>{fmt(peak)}</span>
													{hot && <span className="sr-only">, near the limit</span>}
												</span>
											)
										)}
									</div>
									{loading ? (
										<div role="status" className="mt-1 flex h-36 items-center justify-center gap-2 text-fg3">
											<Spinner />
											Loading metrics…
										</div>
									) : failed ? (
										<div className="mt-1 h-36" />
									) : data.length === 0 ? (
										<div className="mt-1 flex h-36 items-center justify-center rounded-md border border-dashed border-line text-[12px] text-fg3">
											No metrics in this range
										</div>
									) : (
										<div className="mt-1">
											<ChartContainer
												role="group"
												aria-label={`${panel.title} usage`}
												config={CHART_CONFIG}
												className="tv-infra-chart h-36 w-full aspect-auto"
											>
												<ComposedChart
													data={data}
													margin={{ top: PLOT_TOP, right: PLOT_RIGHT, bottom: 0, left: 0 }}
													onMouseMove={(state) => {
														const time = Number(state.activeLabel);
														if (Number.isFinite(time)) setHoverTime(time);
													}}
													onMouseLeave={() => {
														setHoverTime(null);
													}}
												>
													<CartesianGrid vertical={false} stroke="var(--line)" />
													<XAxis
														dataKey="time"
														type="number"
														domain={[from, to]}
														ticks={timeAxis(from, to, timePref)}
														tickFormatter={(time: number) => formatHourMinute(time, timePref)}
														tickLine={false}
														axisLine={false}
														minTickGap={30}
														height={X_AXIS_HEIGHT}
														allowDataOverflow
													/>
													<YAxis
														{...(axis === undefined
															? { domain: [0, "auto"] }
															: { domain: [0, axis.maximum], ticks: axis.ticks })}
														tickFormatter={fmt}
														tickLine={false}
														axisLine={false}
														width={AXIS_WIDTH}
													/>
													<ReferenceLine x={start} stroke="var(--fg2)" strokeDasharray="3 3" />
													{limit !== undefined && (
														<ReferenceLine
															y={limit}
															stroke="var(--err)"
															strokeDasharray="4 3"
															strokeOpacity={0.6}
															label={{
																value: `limit ${fmt(limit)}`,
																fill: "var(--err)",
																fontSize: 10.5,
																position: "insideBottomRight",
															}}
														/>
													)}
													{hoverTime !== null && <ReferenceLine x={hoverTime} stroke="var(--fg3)" />}
													<ChartTooltip cursor={false} content={() => null} />
													{network ? (
														<>
															<Line
																dataKey="value"
																name="In"
																stroke={panel.color}
																dot={loneSampleDot(data.filter((row) => row.value !== undefined).length, panel.color)}
																isAnimationActive={false}
															/>
															<Line
																dataKey="out"
																name="Out"
																stroke={panel.color}
																strokeDasharray="4 3"
																dot={loneSampleDot(data.filter((row) => row.out !== undefined).length, panel.color)}
																isAnimationActive={false}
															/>
														</>
													) : (
														<Area
															type="monotone"
															dataKey="value"
															stroke={panel.color}
															fill={panel.color}
															fillOpacity={0.1}
															isAnimationActive={false}
														/>
													)}
												</ComposedChart>
											</ChartContainer>
										</div>
									)}
								</section>
							);
						})}
					</div>
				</>
			)}
		</section>
	);
}
