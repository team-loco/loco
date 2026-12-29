import { loneSampleDot } from "@/lib/chart-dot";
import { axisTimeTick } from "@/components/design/axis-time-tick";
import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { CartesianGrid, ComposedChart, Line, XAxis, YAxis, usePlotArea } from "recharts";

import { MarkerHit, MarkerTag } from "@/components/design/MarkerTag";
import { ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/design/Chart";
import { PartialError } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";
import { useHeldError } from "@/hooks/useHeldError";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { mergeMarkers } from "@/lib/deploy-markers";
import type { LimitStep } from "@/lib/limit-history";
import { formatAxisTime, formatFullTime, timeAxis } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { chartMax, limitLabelX } from "./chart-layout";
import { type AllocationRow, type ChartMarker, type MetricRange, RANGE_MS, allocationRows, usageRows } from "./metric";

const AXIS_FONT = 11;
const CHAR_PX = 6;
const MARKER_BAND = 14;
const LIMIT_LABEL_X = 64;
const LABEL_HEIGHT = 13;
const GRID_FRACTIONS = [0, 0.2, 0.4, 0.6, 0.8, 1];
const ERR_LINE = "color-mix(in oklch, var(--err) 55%, transparent)";
const ERR_LABEL = "color-mix(in oklch, var(--err) 80%, var(--fg2))";

/** How a chart's values read on its axis: the divisor into the unit, the unit, and the digits shown. */
export interface AxisScale {
	divisor: number;
	unit: string;
	decimals: number;
}

function axisNumber(value: number, scale: AxisScale): string {
	return String(Number((value / scale.divisor).toFixed(scale.decimals)));
}

/** Axis numbers, the limit and the event markers, drawn inside the plot with the limit label clear of the axis numbers. */
function ChartAnnotations({
	from,
	to,
	max,
	scale,
	limit,
	limitLabel,
	limitFrom,
	allocations,
	markers,
}: {
	from: number;
	to: number;
	max: number;
	scale: AxisScale;
	limit: number | undefined;
	limitLabel: string;
	limitFrom: number;
	allocations: readonly AllocationRow[];
	markers: readonly ChartMarker[];
}) {
	const area = usePlotArea();
	if (area === undefined) return null;
	const yAt = (value: number) => area.y + area.height * (1 - value / max);
	const xAt = (ms: number) => area.x + ((ms - from) / Math.max(1, to - from)) * area.width;
	const inRange = mergeMarkers(
		markers.filter((m) => m.ms >= from && m.ms <= to).map((m) => ({ ...m, x: xAt(m.ms) })),
		area.x,
		area.x + area.width,
	);
	const limitY = yAt(limit ?? 0);
	const limitPath = allocations
		.map((row, i) => {
			if (row.limit === undefined) return "";
			const x = xAt(row.time);
			const y = yAt(row.limit);
			return allocations[i - 1]?.limit === undefined ? `M${x} ${y}` : `H${x}V${y}`;
		})
		.join("");
	const labelWidth = limitLabel.length * CHAR_PX + 6;
	const labelX = limitLabelX(
		Math.min(Math.max(area.x + LIMIT_LABEL_X, xAt(limitFrom)), area.x + area.width - labelWidth),
		labelWidth,
		inRange.map((m) => m.x),
		area.x + area.width,
	);
	return (
		<g pointerEvents="none" fontFamily="var(--font-mono)" fontSize={10}>
			{inRange.map((m) => (
				<line
					key={m.x}
					x1={m.x}
					x2={m.x}
					y1={area.y - MARKER_BAND}
					y2={area.y + area.height}
					stroke="var(--fg4)"
					strokeDasharray="3 3"
				/>
			))}
			{inRange.map((m) =>
				m.label === "" ? (
					<MarkerHit key={m.x} x={m.x} y={area.y - MARKER_BAND} height={area.height + MARKER_BAND} tip={m.tip} />
				) : (
					<MarkerTag
						key={m.x}
						start={m.start}
						y={area.y - MARKER_BAND}
						width={m.width}
						height={LABEL_HEIGHT}
						label={m.label}
						tip={m.tip}
					/>
				),
			)}
			<path d={limitPath} fill="none" stroke={ERR_LINE} strokeDasharray="4 4" strokeWidth={1} />
			{GRID_FRACTIONS.slice(0, -1).map((q) => (
				<text key={q} x={area.x + 2} y={yAt(max * q) - 4} fill="var(--fg4)">
					{axisNumber(max * q, scale)}
				</text>
			))}
			{limit !== undefined && (
				<>
					<rect
						x={labelX - 3}
						y={limitY - LABEL_HEIGHT - 2}
						width={labelWidth}
						height={LABEL_HEIGHT}
						rx={3}
						fill="var(--panel)"
					/>
					<text x={labelX} y={limitY - 6} fill={ERR_LABEL}>
						{limitLabel}
					</text>
				</>
			)}
		</g>
	);
}

/** One average line per region, with the limit as a dashed line. */
export function RegionAverages({
	title,
	metricName,
	unitsPerValue,
	regions,
	workspaceId,
	environmentId,
	resourceId,
	range,
	limits,
	markers,
	format,
	scale,
}: {
	title: string;
	metricName: string;
	unitsPerValue: number;
	regions: string[];
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	range: MetricRange;
	limits: Map<string, LimitStep[]>;
	markers: readonly ChartMarker[];
	format: (value: number) => string;
	/** The unit the axis and the limit label read in, given the limit. */
	scale: (limit: number) => AxisScale;
}) {
	const timePref = useTimePreferences();
	const transport = useTransport();
	const results = useQueries({
		queries: regions.map((region) =>
			metricsQueryOptions(transport, {
				workspaceId,
				resourceIds: [resourceId],
				spanMs: RANGE_MS[range],
				metricName,
				environmentId,
				region,
				aggregation: "avg",
			}),
		),
	});
	// A region retried after an error stays failed until the retry answers.
	const failed = (r: (typeof results)[number]) => r.isError || (r.isFetching && r.errorUpdatedAt > r.dataUpdatedAt);
	const loading = results.some((r) => r.isLoading && !failed(r));
	const failedRegions = new Set(regions.filter((_, i) => results[i] !== undefined && failed(results[i])));
	const failedResults = results.filter(failed);
	const error = useHeldError(
		results.find((r) => r.error !== null)?.error ?? null,
		results.some((r) => r.isFetching),
	);
	const data = usageRows(
		regions.map((region, i) => ({ region, values: results[i]?.data ?? [] })),
		resourceId,
		unitsPerValue,
	);
	const to = Math.max(0, ...results.map((r) => r.dataUpdatedAt));
	const from = to - RANGE_MS[range];
	const allocations = allocationRows(limits, from, to);
	const limit = allocations.at(-1)?.limit;
	const limitFrom = allocations[allocations.findLastIndex((row) => row.limit !== limit) + 1]?.time ?? from;
	const peak = Math.max(0, ...data.flatMap((row) => regions.map((region) => row[region] ?? 0)));
	const top = Math.max(0, ...allocations.map((row) => row.limit ?? 0));
	const axisScale = scale(limit ?? peak);
	const max = chartMax(peak, limit ?? 0, top);
	const limitNumber = limit === undefined ? "" : axisNumber(limit, axisScale);
	const limitLabel = `limit ${limitNumber} ${axisScale.unit}`;
	const latest = (region: string) => data.findLast((row) => row[region] !== undefined)?.[region];
	const legendValue = (region: string, value: number | undefined) =>
		failedRegions.has(region) ? (
			<span className="ml-1.5 text-[12px] text-bad-fg">Failed to load</span>
		) : (
			<span className="ml-1.5 font-mono text-[12px] text-foreground">{value === undefined ? "—" : format(value)}</span>
		);
	const config = Object.fromEntries(
		regions.map((region, i) => [region, { label: region, color: `var(--series-${i.toString()})` }]),
	);
	return (
		<div className="flex min-w-0 flex-col gap-2.5">
			<div className="flex items-center gap-2">
				<span className="text-[14px] font-medium">{title}</span>
				<span className="text-[12px] text-fg3">{regions.length > 1 ? "average per region" : "average"}</span>
			</div>
			<div className="flex flex-wrap gap-x-[22px] gap-y-1.5 text-[12.5px] text-fg2">
				{regions.map((region, i) => {
					const value = latest(region);
					return (
						<span key={region} className="inline-flex items-center gap-1.5">
							<span
								aria-hidden
								className="size-2 rounded-[2px] in-data-[theme=neobrutal]:ring-[1.5px] in-data-[theme=neobrutal]:ring-(--ink)"
								style={{ backgroundColor: `var(--series-${i.toString()})` }}
							/>
							<span className="font-mono">{region}</span>
							{!loading && legendValue(region, value)}
						</span>
					);
				})}
			</div>
			{failedResults.length > 0 && (
				<PartialError
					title={`Couldn’t load metrics for ${[...failedRegions].join(", ")}`}
					error={error}
					onRetry={async () => await Promise.all(failedResults.map(async (r) => await r.refetch()))}
				/>
			)}
			{loading ? (
				<Skeleton className="h-[170px] w-full" />
			) : data.length === 0 ? (
				<div className="flex h-[170px] items-center justify-center rounded-md border border-dashed border-line2 text-sm text-fg3">
					{failedResults.length > 0 ? "Failed to load metrics" : "No data in this range"}
				</div>
			) : (
				<ChartContainer
					config={config}
					className="aspect-auto h-[170px] w-full"
					aria-label={`${title}: ${regions.length > 1 ? "average per region" : "average"}`}
				>
					<ComposedChart data={data} margin={{ top: MARKER_BAND, right: 4, bottom: 0, left: 0 }}>
						<CartesianGrid vertical={false} stroke="var(--line)" syncWithTicks />
						<XAxis
							dataKey="time"
							type="number"
							scale="time"
							domain={[from, to]}
							allowDataOverflow
							ticks={timeAxis(from, to, timePref)}
							interval="preserveStartEnd"
							minTickGap={24}
							tickFormatter={(time: number) => formatAxisTime(time, from, to, timePref)}
							tick={axisTimeTick(from, to, timePref, AXIS_FONT)}
							tickLine={false}
							axisLine={false}
						/>
						<YAxis hide domain={[0, max]} ticks={GRID_FRACTIONS.map((q) => max * q)} interval={0} allowDataOverflow />
						<ChartAnnotations
							from={from}
							to={to}
							max={max}
							scale={axisScale}
							limit={limit}
							limitLabel={limitLabel}
							limitFrom={limitFrom}
							allocations={allocations}
							markers={markers}
						/>
						<ChartTooltip
							content={
								<ChartTooltipContent
									formatter={(value, name) => `${String(name)} ${format(Number(value))}`}
									labelFormatter={(_label, payload) => {
										const time = (payload[0]?.payload as { time?: number } | undefined)?.time;
										return time === undefined ? "" : formatFullTime(time, false, timePref);
									}}
								/>
							}
						/>
						{regions.map((region, i) => (
							<Line
								key={region}
								dataKey={region}
								stroke={`var(--series-${i.toString()})`}
								strokeWidth={1.75}
								dot={loneSampleDot(
									data.filter((row) => row[region] !== undefined).length,
									`var(--series-${i.toString()})`,
								)}
								isAnimationActive={false}
								connectNulls
							/>
						))}
					</ComposedChart>
				</ChartContainer>
			)}
		</div>
	);
}
