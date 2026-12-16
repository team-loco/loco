import { Skeleton } from "@/components/design/Skeleton";
import { formatBinary } from "@/lib/bucket";
import { formatCount } from "@/lib/format";
import { cn } from "@/lib/utils";

import type { BucketStorage } from "./useBucketStorage";

const WARN_AT = 0.9;

function fill(used: number): string {
	if (used >= 1) return "bg-err";
	return used >= WARN_AT ? "bg-warn" : "bg-foreground";
}

function noLimitText(first: boolean, failed: boolean): string {
	const text = failed ? "couldn't read the limit" : "no limit set";
	return first ? text.charAt(0).toUpperCase() + text.slice(1) : `, ${text}`;
}

/** What the bucket stores against its size limit. */
export function StorageMeter({ storage }: { storage: BucketStorage }) {
	const { sizeBytes, objects, limitBytes, loading, limitLoading, limitFailed } = storage;
	if (loading || limitLoading)
		return <Skeleton role="status" aria-label="Loading storage" className="h-[74px] w-full rounded-card" />;
	const limit = limitBytes === undefined ? undefined : Number(limitBytes);
	const used = sizeBytes === undefined || limit === undefined ? undefined : sizeBytes / limit;
	return (
		<div data-slot="storage-meter" className="flex flex-col gap-2.5 rounded-card bg-panel px-5 py-4">
			<div className="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
				<span className="text-[14px] font-medium">
					{sizeBytes === undefined ? "No size reported yet" : `${formatBinary(sizeBytes)} stored`}
					{limit !== undefined && <span className="font-normal text-fg3">{` of ${formatBinary(limit)}`}</span>}
				</span>
				<span className="text-[13px] text-fg3">
					{objects === undefined ? "" : `${formatCount(objects)} ${objects === 1 ? "object" : "objects"}`}
					{limit === undefined && noLimitText(objects === undefined, limitFailed)}
				</span>
			</div>
			{used !== undefined && (
				<div
					role="progressbar"
					aria-label="Storage used"
					aria-valuemin={0}
					aria-valuemax={100}
					aria-valuenow={Math.min(100, Math.round(used * 100))}
					className="h-1.5 overflow-hidden rounded-[3px] bg-line"
				>
					<div className={cn("h-full rounded-[3px]", fill(used))} style={{ width: `${Math.min(100, used * 100)}%` }} />
				</div>
			)}
			{used !== undefined && used >= 1 && (
				<span className="text-[12.5px] text-bad-fg">
					The bucket is full. Writes are refused until objects are deleted.
				</span>
			)}
		</div>
	);
}
