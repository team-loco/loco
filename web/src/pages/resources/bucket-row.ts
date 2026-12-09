import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";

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

/** The newest value of a gauge for one resource. */
export function latestGauge(series: readonly MetricSeries[] | undefined, resourceId: string): number | undefined {
	let latest: { time: number; value: number } | undefined;
	for (const s of series ?? []) {
		if (s.resourceId !== resourceId) continue;
		for (const p of s.points) {
			const time = maybeTsMs(p.timestamp);
			if (time !== undefined && (latest === undefined || time >= latest.time)) latest = { time, value: p.value };
		}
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
