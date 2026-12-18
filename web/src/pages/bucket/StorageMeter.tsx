import { Skeleton } from "@/components/design/Skeleton";
import { formatBinary } from "@/lib/bucket";
import { formatCount } from "@/lib/format";

import type { BucketStorage } from "./useBucketStorage";

/** What the bucket stores and how many objects it holds. */
export function StorageMeter({ storage }: { storage: BucketStorage }) {
	const { sizeBytes, objects, loading } = storage;
	if (loading) return <Skeleton role="status" aria-label="Loading storage" className="h-[52px] w-full rounded-card" />;
	return (
		<div
			data-slot="storage-meter"
			className="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1 rounded-card bg-panel px-5 py-4"
		>
			<span className="text-[14px] font-medium">
				{sizeBytes === undefined ? "No size reported yet" : `${formatBinary(sizeBytes)} stored`}
			</span>
			<span className="text-[13px] text-fg3">
				{objects === undefined ? "" : `${formatCount(objects)} ${objects === 1 ? "object" : "objects"}`}
			</span>
		</div>
	);
}
