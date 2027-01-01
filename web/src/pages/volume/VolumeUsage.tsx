import { useQuery } from "@connectrpc/connect-query";
import { listVolumeUsage } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useHeldRead } from "@/hooks/useHeldError";
import { useNow } from "@/hooks/useNow";
import { formatBinary } from "@/lib/bucket";
import { limitTone } from "@/lib/limits";
import { formatRelative, maybeTsMs } from "@/lib/time";
import { cn } from "@/lib/utils";

const USAGE_REFRESH_MS = 60_000;
const CLOCK_TICK_MS = 60_000;

const BAR_TONE = { warn: "bg-warn", bad: "bg-err" };

/** How full the volume was when last measured. A volume never measured says so, and shows no amount. */
export function VolumeUsageSection({ resourceId, environmentId }: { resourceId: string; environmentId: string }) {
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const query = useQuery(
		listVolumeUsage,
		{ environmentId, resourceIds: [resourceId] },
		{ refetchInterval: USAGE_REFRESH_MS },
	);
	const error = useHeldRead(query);
	const usage = query.data?.volumes.find((volume) => volume.resourceId === resourceId);
	const body = () => {
		if (query.data === undefined && error === null)
			return <Skeleton role="status" aria-label="Loading space used" className="h-12 w-full" />;
		if (query.data === undefined)
			return <PartialError title="Couldn’t load how full the volume is" error={error} onRetry={query.refetch} />;
		if (usage === undefined)
			return (
				<p className="m-0 text-[13.5px] text-fg3">
					Not measured yet. Loco measures a volume while a service or job uses it.
				</p>
			);
		const used = Number(usage.usedBytes);
		const capacity = Number(usage.capacityBytes);
		const percent = capacity === 0 ? 0 : Math.min(100, Math.round((used / capacity) * 100));
		const tone = limitTone({
			count: used,
			limit: capacity,
			noun: "",
			scope: "",
		});
		const measuredMs = maybeTsMs(usage.measuredAt);
		return (
			<div className="flex flex-col gap-2">
				<div className="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
					<span className="text-[14px] font-medium">{`${formatBinary(used)} of ${formatBinary(capacity)} used`}</span>
					{measuredMs !== undefined && (
						<span className="text-[13px] text-fg3">{`Measured ${formatRelative(measuredMs, nowMs, { past: true })}`}</span>
					)}
				</div>
				<div
					role="meter"
					aria-label="Space used"
					aria-valuemin={0}
					aria-valuemax={100}
					aria-valuenow={percent}
					className="h-2 overflow-hidden rounded-full bg-panel2"
				>
					<div
						className={cn("h-full", tone === null ? "bg-fg3" : BAR_TONE[tone])}
						style={{ width: `${percent.toString()}%` }}
					/>
				</div>
			</div>
		);
	};
	return (
		<Section title="Space used">
			<div className="px-5 py-4">{body()}</div>
		</Section>
	);
}
