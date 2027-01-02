import { Area, AreaChart, CartesianGrid, ReferenceLine, YAxis } from "recharts";

import { ChartContainer, ChartTooltip } from "@/components/design/Chart";
import { ChartTimeAxis } from "@/components/design/ChartTimeAxis";
import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { formatBinary } from "@/lib/bucket";
import { DAY_MS, formatMonthDayYear } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { sizeLabel } from "@/lib/volume";

import { READING_DAYS, type VolumeReadings } from "./useVolumeReadings";

const GIB = 1024 ** 3;
const AXIS_WIDTH = 64;
const MARGIN = { top: 18, right: 4, bottom: 4, left: 4 };

interface Point {
	t: number;
	used: number | null;
}

/** A dot on each reading with none the day before or after, which has no line to draw it. */
function loneReadingDot(points: readonly Point[]) {
	return function LoneReading({ cx, cy, index = 0 }: { cx?: number; cy?: number; index?: number }) {
		const alone = points[index - 1]?.used == null && points[index + 1]?.used == null;
		const radius = alone && points[index]?.used != null ? 2.5 : 0;
		return <circle key={index} data-slot="lone-reading" cx={cx} cy={cy} r={radius} fill="var(--brand)" />;
	};
}

/** The day and the space used of the reading under the pointer. */
function ReadingTooltip({ active, payload }: { active?: boolean; payload?: { payload: Point }[] }) {
	const pref = useTimePreferences();
	const point = payload?.[0]?.payload;
	const used = point?.used;
	if (!active || point === undefined || used == null) return null;
	return (
		<div className="rounded-md border border-line bg-background px-2.5 py-1.5 text-[12px] shadow-overlay">
			<div className="text-fg3">{formatMonthDayYear(point.t, { ...pref, zone: "utc" })}</div>
			<div className="font-mono">{`${formatBinary(used)} used`}</div>
		</div>
	);
}

/** The space used on each of the last 30 days against the volume's size. */
export function VolumeUsageChart({
	history,
	sizeGib,
	nowMs,
}: {
	history: VolumeReadings;
	sizeGib: number;
	nowMs: number;
}) {
	const { readings, readingsError } = history;
	const size = sizeGib * GIB;
	const to = Math.floor(nowMs / DAY_MS) * DAY_MS;
	const from = to - (READING_DAYS - 1) * DAY_MS;
	// A day with no reading breaks the line.
	const byDay = new Map(readings?.map((reading) => [reading.t, reading.used]));
	const points = Array.from({ length: READING_DAYS }, (_, i): Point => {
		const t = from + i * DAY_MS;
		return { t, used: byDay.get(t) ?? null };
	});
	const measured = points.some((point) => point.used !== null);
	const top = Math.max(size, ...points.map((point) => point.used ?? 0));

	const body = () => {
		if (readings === undefined)
			return readingsError !== null ? null : (
				<Skeleton role="status" aria-label="Loading usage history" className="h-40 w-full" />
			);
		if (!measured)
			return (
				<p className="m-0 text-[13.5px] text-fg3">
					No readings in the last 30 days. Loco measures a volume while a service or job uses it.
				</p>
			);
		return (
			<ChartContainer
				config={{ used: { label: "Used", color: "var(--brand)" } }}
				className="aspect-auto h-44 w-full"
				role="img"
				aria-label="Space used over the last 30 days"
			>
				<AreaChart data={points} margin={MARGIN}>
					<CartesianGrid vertical={false} />
					<ChartTimeAxis utc from={from} to={to} dataKey="t" inset={AXIS_WIDTH + MARGIN.left + MARGIN.right} />
					<YAxis
						width={AXIS_WIDTH}
						domain={[0, top]}
						ticks={[0, size / 2, size]}
						tickFormatter={formatBinary}
						tickLine={false}
						axisLine={false}
					/>
					<ReferenceLine
						y={size}
						stroke="var(--err)"
						strokeDasharray="4 4"
						label={{
							value: `size ${sizeLabel(sizeGib)}`,
							position: "insideBottomRight",
							fill: "var(--err)",
							fontSize: 11,
						}}
					/>
					<ChartTooltip content={<ReadingTooltip />} />
					<Area
						dataKey="used"
						stroke="var(--brand)"
						strokeWidth={2}
						fill="var(--brand)"
						fillOpacity={0.12}
						dot={loneReadingDot(points)}
						isAnimationActive={false}
						connectNulls={false}
					/>
				</AreaChart>
			</ChartContainer>
		);
	};

	return (
		<Section title="Usage" actions={<span className="text-[12.5px] text-fg3">Last 30 days</span>}>
			<div className="px-5 py-4">
				{readingsError !== null && (
					<PartialError title="Couldn’t load the usage history" error={readingsError} onRetry={history.retryReadings} />
				)}
				{body()}
			</div>
		</Section>
	);
}
