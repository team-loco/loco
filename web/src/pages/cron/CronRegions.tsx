import { Section } from "@/components/design/Page";
import { ResourceStatusBadge } from "@/components/design/StatusBadge";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";

import { OutcomeBadge } from "./OutcomeBadge";
import { durationLabel, relativeLabel, runDurationMs } from "./runs";
import type { RegionCron } from "./state";

/** Each region's health, next run and last finished run. */
export function CronRegions({
	regions,
	paused,
	nowMs,
	onOpenRun,
}: {
	regions: readonly RegionCron[];
	paused: boolean;
	nowMs: number;
	onOpenRun: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	if (regions.length < 2) return null;
	return (
		<Section title="Regions">
			<ul aria-label="Regions" className="m-0 flex list-none flex-col p-0">
				{regions.map(({ region, status, last, nextMs }) => {
					const lastEnd = last === undefined ? undefined : maybeTsMs(last.finishedAt);
					const lastDuration = last === undefined ? undefined : runDurationMs(last, nowMs);
					return (
						<li
							key={region}
							className="grid grid-cols-[minmax(0,1fr)] items-center gap-x-6 gap-y-2 border-b border-line px-5 py-3 text-[13px] last:border-b-0 md:grid-cols-[120px_120px_minmax(0,1fr)_minmax(0,1fr)]"
						>
							<span className="font-mono text-[12.5px]">{region}</span>
							<span>
								<ResourceStatusBadge status={status} />
							</span>
							<span className="flex min-w-0 flex-col gap-0.5">
								<span className="text-[12px] text-fg3">Next run</span>
								{paused ? (
									<span>Paused</span>
								) : nextMs === undefined ? (
									<span className="text-fg3">—</span>
								) : (
									<span>
										{formatDateTime(nextMs, false, false, pref)}{" "}
										<span className="text-fg3">{relativeLabel(nextMs, nowMs)}</span>
									</span>
								)}
							</span>
							<span className="flex min-w-0 flex-col gap-0.5">
								<span className="text-[12px] text-fg3">Last result</span>
								{last === undefined ? (
									<span className="text-fg3">No finished run</span>
								) : (
									<button
										type="button"
										className="flex min-w-0 items-center gap-2 text-left"
										onClick={() => {
											onOpenRun(last.id);
										}}
									>
										<OutcomeBadge outcome={last.outcome} attempts={last.attemptCount} />
										<span className="truncate text-fg3">
											{lastEnd === undefined ? "" : relativeLabel(lastEnd, nowMs)}
											{lastDuration === undefined ? "" : `, took ${durationLabel(lastDuration)}`}
										</span>
									</button>
								)}
							</span>
						</li>
					);
				})}
			</ul>
		</Section>
	);
}
