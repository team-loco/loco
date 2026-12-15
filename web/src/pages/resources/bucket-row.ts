import type { RequestMetricBucket } from "@gen/loco/observability/v1/observability_pb";

import { maybeTsMs } from "@/lib/time";
import { formatBinary, ttfbMillis } from "@/lib/bucket";
import { trafficValue } from "@/lib/traffic";

/** What the list shows of one bucket: its stored size, object count, last hour of requests and tail latency. */
export interface BucketUsage {
	sizeBytes: number | undefined;
	objects: number | undefined;
	/** Requests per second, oldest first. */
	requests: number[];
	p95Ms: number | undefined;
}

/**
 * A resource's requests per second over the `spanMs` before `endMs`, oldest first, one value per
 * interval of `intervalSeconds` with zero for the intervals that saw no requests, added up across
 * regions. Nothing without request buckets.
 */
export function requestRates(
	buckets: readonly RequestMetricBucket[] | undefined,
	resourceId: string,
	intervalSeconds: number,
	{ endMs, spanMs }: { endMs: number; spanMs: number },
): number[] {
	if (buckets === undefined) return [];
	const stepMs = intervalSeconds * 1000;
	const byTime = new Map<number, number>();
	for (const bucket of buckets) {
		if (bucket.resourceId !== resourceId) continue;
		const time = maybeTsMs(bucket.timestamp);
		if (time !== undefined) byTime.set(time, (byTime.get(time) ?? 0) + Number(bucket.requests) / intervalSeconds);
	}
	const newestMs = Math.floor(endMs / stepMs) * stepMs;
	const steps = Math.round(spanMs / stepMs);
	return Array.from({ length: steps }, (_, i) => byTime.get(newestMs - (steps - 1 - i) * stepMs) ?? 0);
}

/** The time to first byte p95 of the newest gateway bucket of the resource that has one. */
export function latestP95(buckets: readonly RequestMetricBucket[] | undefined, resourceId: string): number | undefined {
	let latest: { time: number; value: number } | undefined;
	for (const bucket of buckets ?? []) {
		if (bucket.resourceId !== resourceId) continue;
		const time = maybeTsMs(bucket.timestamp);
		const value = ttfbMillis(bucket.ttfbP95Millis);
		if (time === undefined || value === undefined) continue;
		const isNewest = latest === undefined || time >= latest.time;
		if (isNewest) latest = { time, value };
	}
	return latest?.value;
}

const DASH = "—";

export function sizeLabel(usage: BucketUsage | undefined): string {
	return usage?.sizeBytes === undefined ? DASH : formatBinary(usage.sizeBytes);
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
