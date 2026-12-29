import type { ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { formatClock, formatDateTime, formatHourMinute, formatMonthDay } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import type { TrafficWindow } from "@/lib/traffic";

import { INTERNET, type TrafficEdge } from "./graph";
import { MapError } from "./MapError";
import type { Traffic } from "./useTraffic";

/** Periods shorter than this are told to the second. */
const SECONDS_BELOW_MS = 5 * 60_000;

/** "from Dec 28, 14:02 to 14:05", with the second day named when it is another one. */
function usePeriodText() {
	const pref = useTimePreferences();
	return ({ startMs, endMs }: TrafficWindow) => {
		const seconds = endMs - startMs < SECONDS_BELOW_MS;
		const sameDay = formatMonthDay(startMs, pref) === formatMonthDay(endMs, pref);
		const time = (ms: number) => formatDateTime(ms, seconds, false, pref);
		const clock = seconds ? formatClock(endMs, false, pref) : formatHourMinute(endMs, pref);
		const end = sameDay ? clock : time(endMs);
		return `from ${time(startMs)} to ${end}`;
	};
}

/** A notice on its own line under the legend. */
function Below({ children }: { children: ReactNode }) {
	return <div className="order-last w-full">{children}</div>;
}

/** What the traffic lines stand for: the period read, or why there are none. */
export function TrafficStatus({
	traffic,
	edges,
	left,
	drawn,
	error,
	onRetry,
	onShowVariables,
}: {
	traffic: Traffic | undefined;
	/** The traffic lines on the map. */
	edges: readonly TrafficEdge[];
	/** How many of the `drawn` resources the read leaves out. */
	left: number;
	drawn: number;
	error: unknown;
	onRetry: () => Promise<unknown>;
	onShowVariables: () => void;
}) {
	const periodText = usePeriodText();
	const failure = error !== null && (
		<Below>
			<MapError title="Couldn’t load the traffic lines" error={error} onRetry={onRetry} />
		</Below>
	);
	const variables = (
		<Button variant="outline" size="sm" onClick={onShowVariables}>
			Show variables
		</Button>
	);
	if (traffic === undefined)
		return (
			failure || (
				<p role="status" className="m-0 text-[12.5px] text-fg3">
					Reading traffic…
				</p>
			)
		);
	if (traffic.state === "tooMuch")
		return (
			<>
				{failure}
				<Below>
					<Notice action={variables}>There is too much traffic in this environment to draw lines.</Notice>
				</Below>
			</>
		);
	const period = traffic.period === undefined ? "" : ` ${periodText(traffic.period)}`;
	const between = edges.some((edge) => edge.from !== INTERNET);
	return (
		<>
			{failure}
			{!failure && traffic.internetError !== undefined && (
				<Below>
					<MapError title="Couldn’t load the calls from the internet" error={traffic.internetError} onRetry={onRetry} />
				</Below>
			)}
			{between ? (
				<p className="m-0 text-[12.5px] text-fg3">Calls seen{period}. Only calls seen in that time have a line.</p>
			) : (
				<Below>
					<Notice action={variables}>
						No calls between resources were seen{period}. Traffic lines come from traces, so your apps must send them.
					</Notice>
				</Below>
			)}
			{left > 0 && (
				<p className="m-0 text-[12.5px] text-fg3">
					Calls were read for {drawn - left} of {drawn} resources.
				</p>
			)}
		</>
	);
}
