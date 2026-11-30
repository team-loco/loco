import { useQuery } from "@connectrpc/connect-query";
import { CronMissedReason, type CronMissedTicks } from "@gen/loco/deployment/v1/cron_pb";
import { listCronMissedTicks } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";

const REASONS: Partial<Record<CronMissedReason, string>> = {
	[CronMissedReason.CLUSTER_DOWN]: "The cluster was down",
	[CronMissedReason.STILL_RUNNING]: "Still running",
	[CronMissedReason.PAUSED]: "Paused",
	[CronMissedReason.BACKLOG]: "Waiting to save finished runs",
	[CronMissedReason.SCHEDULE_CHANGED]: "The schedule changed",
};

const POLL_MS = 30_000;
const SHOWN = 10;

function range(missed: CronMissedTicks, pref: ReturnType<typeof useTimePreferences>): string {
	const from = maybeTsMs(missed.from);
	const to = maybeTsMs(missed.to);
	if (from === undefined) return "";
	const first = formatDateTime(from, false, false, pref);
	return to === undefined || to === from ? first : `${first} to ${formatDateTime(to, false, false, pref)}`;
}

/** The scheduled times that started no run, with the reason of each range. Nothing shows while there are none. */
export function CronMissed({
	resourceId,
	environmentId,
	showRegion,
}: {
	resourceId: string;
	environmentId: string;
	showRegion: boolean;
}) {
	const pref = useTimePreferences();
	const query = useQuery(
		listCronMissedTicks,
		{ resourceId, environmentId, pageSize: SHOWN },
		{ refetchInterval: POLL_MS },
	);
	const missed = query.data?.missed ?? [];
	const total = missed.reduce((n, m) => n + m.count, 0);
	if (query.error !== null)
		return (
			<Section title="Missed runs">
				<ErrorState error={query.error} what="missed runs" rpc={listCronMissedTicks} onRetry={query.refetch} />
			</Section>
		);
	if (missed.length === 0) return null;
	return (
		<Section title="Missed runs" count={query.data?.nextPageToken === "" ? total : `${total.toString()}+`}>
			<ul aria-label="Missed runs" className="m-0 flex list-none flex-col p-0">
				{missed.map((m) => (
					<li
						key={`${m.region}-${String(maybeTsMs(m.from))}-${m.reason.toString()}`}
						className="grid grid-cols-[minmax(0,1fr)_auto] items-baseline gap-x-4 border-t border-line px-5 py-2.5 text-[13px] first:border-t-0"
					>
						<span className="flex min-w-0 flex-col gap-0.5">
							<span className="font-mono text-[12.5px]">{range(m, pref)}</span>
							<span className="text-[12.5px] text-fg3">
								{REASONS[m.reason] ?? "Unknown reason"}
								{showRegion && <span className="font-mono"> · {m.region}</span>}
							</span>
						</span>
						<span className="font-mono text-[12px] text-fg2">
							{m.count} {m.count === 1 ? "run" : "runs"}
						</span>
					</li>
				))}
			</ul>
		</Section>
	);
}
