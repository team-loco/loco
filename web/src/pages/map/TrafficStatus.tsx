import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { formatClock, formatDateTime, formatHourMinute, formatMonthDay } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import type { TrafficWindow } from "@/lib/traffic";

import { INTERNET } from "./graph";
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

/** What the traffic lines stand for: the period read, or why there are none. */
export function TrafficStatus({
	traffic,
	error,
	onRetry,
	onShowVariables,
}: {
	traffic: Traffic | undefined;
	error: unknown;
	onRetry: () => Promise<unknown>;
	onShowVariables: () => void;
}) {
	const periodText = usePeriodText();
	const failure = error !== null && (
		<MapError title="Couldn’t load the traffic lines" error={error} onRetry={onRetry} />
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
				<Notice action={variables}>There is too much traffic in this environment to draw lines.</Notice>
			</>
		);
	const period = traffic.period === undefined ? "" : ` ${periodText(traffic.period)}`;
	const between = traffic.edges.some((edge) => edge.from !== INTERNET);
	return (
		<>
			{failure}
			{between ? (
				<p className="m-0 text-[12.5px] text-fg3">Calls seen{period}. A call with no line was not seen in that time.</p>
			) : (
				<Notice action={variables}>
					No calls between resources were seen{period}. Traffic lines come from traces, so your apps must send them.
				</Notice>
			)}
		</>
	);
}
