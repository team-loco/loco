import type { BucketSpec } from "@gen/loco/deployment/v1/bucket_pb";
import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { resourceConfiguration } from "@/lib/resource-regions";
import { maybeTsMs } from "@/lib/time";

/** The connection variables a bucket provides, in display order. */
export const BUCKET_KEYS = [
	"S3_ENDPOINT",
	"S3_REGION",
	"S3_BUCKET",
	"S3_ACCESS_KEY_ID",
	"S3_SECRET_ACCESS_KEY",
] as const;

/** Metric names the console reads for a bucket; every bucket query takes them from here. */
export const BUCKET_METRICS = {
	sizeBytes: "rustfs_bucket_usage_usage_bytes",
	objects: "rustfs_bucket_usage_objects_total",
	requests: "rustfs_s3_http_requests_total",
} as const;

/** The data point attribute that splits requests by outcome, with the values of its series. */
export const OUTCOME_ATTRIBUTE = "outcome";
export const OUTCOME_CLIENT_ERROR = "4xx";
export const OUTCOME_SERVER_ERROR = "5xx";

/** The newest reading of a gauge read with aggregation `last`, of one resource or of every series; undefined when it has none. */
export function latestGauge(series: readonly MetricSeries[] | undefined, resourceId?: string): number | undefined {
	let latest: { time: number; value: number } | undefined;
	for (const s of series ?? []) {
		if (resourceId !== undefined && s.resourceId !== resourceId) continue;
		for (const point of s.points) {
			const time = maybeTsMs(point.timestamp);
			if (time !== undefined && (latest === undefined || time >= latest.time)) latest = { time, value: point.value };
		}
	}
	return latest?.value;
}

/** A time to first byte in milliseconds; undefined when no request got a first byte. */
export function ttfbMillis(value: number): number | undefined {
	return Number.isNaN(value) ? undefined : value;
}

/** The bucket configuration of a resource in an environment. */
export function configuredBucket(resource: Resource, environmentId: string): BucketSpec | undefined {
	const spec = resourceConfiguration(resource, environmentId)?.spec?.spec;
	return spec?.case === "bucket" ? spec.value : undefined;
}

/** The env block of a service that reads every variable of the bucket by reference. */
export function locoYamlSnippet(slug: string): string {
	const ref = (key: string) => `\${{ ${slug}.${key} }}`;
	return [
		"services:",
		"  web:",
		"    env:",
		`      S3_ENDPOINT: ${ref("S3_ENDPOINT")}`,
		`      S3_BUCKET: ${ref("S3_BUCKET")}`,
		`      AWS_REGION: ${ref("S3_REGION")}`,
		`      AWS_ACCESS_KEY_ID: ${ref("S3_ACCESS_KEY_ID")}`,
		`      AWS_SECRET_ACCESS_KEY: ${ref("S3_SECRET_ACCESS_KEY")}`,
		"",
	].join("\n");
}
