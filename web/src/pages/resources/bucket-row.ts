import type { MetricSeries, RequestMetricBucket } from "@gen/loco/observability/v1/observability_pb";

import { ttfbMillis } from "@/lib/bucket";
import { maybeTsMs } from "@/lib/time";
import { formatBytes, trafficValue } from "@/lib/traffic";

/** What the list shows of one bucket: its stored size, object count, last hour of requests and tail latency. */
export interface BucketUsage {
	sizeBytes: number | undefined;
	objects: number | undefined;
	/** Requests per second, oldest first. */
	requests: number[];
	p95Ms: number | undefined;
}

/** A resource's requests per second over time, oldest first, added up across outcomes. */
export function requestRates(series: readonly MetricSeries[] | undefined, resourceId: string): number[] {
	const byTime = new Map<number, number>();
	for (const s of series ?? []) {
		if (s.resourceId !== resourceId) continue;
		for (const p of s.points) {
			const time = maybeTsMs(p.timestamp);
			if (time !== undefined) byTime.set(time, (byTime.get(time) ?? 0) + p.value);
		}
	}
	return [...byTime].toSorted(([a], [b]) => a - b).map(([, value]) => value);
}

/** The time to first byte p95 of the newest gateway bucket of the resource that has one. */
export function latestP95(buckets: readonly RequestMetricBucket[] | undefined, resourceId: string): number | undefined {
	let latest: { time: number; value: number } | undefined;
	for (const bucket of buckets ?? []) {
		if (bucket.resourceId !== resourceId) continue;
		const time = maybeTsMs(bucket.timestamp);
		const value = ttfbMillis(bucket.ttfbP95Millis);
		if (time !== undefined && value !== undefined && (latest === undefined || time >= latest.time))
			latest = { time, value };
	}
	return latest?.value;
}

const DASH = "—";

export function sizeLabel(usage: BucketUsage | undefined): string {
	return usage?.sizeBytes === undefined ? DASH : formatBytes(usage.sizeBytes);
}

export function objectsLabel(usage: BucketUsage | undefined): string {
	if (usage?.objects === undefined) return "";
	return `${usage.objects.toLocaleString("en-US")} ${usage.objects === 1 ? "object" : "objects"}`;
}

/** The current request rate: per second from one a second, per minute below it. */
export function rateLabel(requests: readonly number[]): string {
	const rate = requests.at(-1);
	if (rate === undefined) return DASH;
	if (rate >= 1) return `${Math.round(rate).toLocaleString("en-US")}/s`;
	const perMinute = Math.round(rate * 60);
	return perMinute < 1 ? "<1/min" : `${perMinute.toString()}/min`;
}

export function latencyLabel(usage: BucketUsage | undefined): string {
	return usage?.p95Ms === undefined ? DASH : trafficValue(usage.p95Ms, "ms");
}

/** The cell of a bucket in a resources list: its size as the tag, its objects and region as the summary. */
export function bucketCellLabels(usage: BucketUsage | undefined, region: string): { tag: string; summary: string } {
	const objects = objectsLabel(usage);
	return { tag: sizeLabel(usage), summary: [objects, region].filter((part) => part !== "").join(", ") };
}
