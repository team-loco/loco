import { XAxis, useChartWidth } from "recharts";

import { axisTimeTick } from "@/components/design/axis-time-tick";
import { fitTimeTicks, formatAxisTime } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";

/** Width of one monospace label character per pixel of font size. */
const CHAR_PER_FONT_PX = 0.63;
/** Room kept between labels when the width is too narrow for the fitted ticks. */
const MIN_TICK_GAP = 8;

/** A chart's x axis with as many round times as its labels leave room for; `inset` is the width the chart gives to its other axes and margins. */
export function ChartTimeAxis({
	from,
	to,
	dataKey,
	inset,
	fontSize = 10.5,
	height,
	axisLine = true,
	utc = false,
}: {
	from: number;
	to: number;
	dataKey: string;
	inset: number;
	fontSize?: number;
	height?: number;
	axisLine?: boolean;
	/** Labels the times in UTC whatever the account shows, for values that belong to a UTC day. */
	utc?: boolean;
}) {
	const accountPref = useTimePreferences();
	const timePref = utc ? ({ ...accountPref, zone: "utc" } as const) : accountPref;
	const chartWidth = useChartWidth();
	const ticks = fitTimeTicks(
		from,
		to,
		timePref,
		chartWidth === undefined ? undefined : chartWidth - inset,
		fontSize * CHAR_PER_FONT_PX,
	);
	return (
		<XAxis
			dataKey={dataKey}
			type="number"
			scale="time"
			domain={[from, to]}
			allowDataOverflow
			ticks={ticks}
			interval="preserveStartEnd"
			minTickGap={MIN_TICK_GAP}
			tickLine={false}
			axisLine={axisLine ? { stroke: "var(--line)" } : false}
			{...(height === undefined ? {} : { height })}
			tickFormatter={(time: number) => formatAxisTime(time, from, to, timePref)}
			tick={axisTimeTick(from, to, timePref, fontSize)}
		/>
	);
}
