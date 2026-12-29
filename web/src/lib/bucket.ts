import type { BucketSpec } from "@gen/loco/deployment/v1/bucket_pb";
import type { BucketAddress } from "@gen/loco/domain/v1/domain_pb";
import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { resourceConfiguration } from "@/lib/resource-regions";
import { maybeTsMs } from "@/lib/time";

/** The connection variables a bucket provides, in display order. */
export const BUCKET_KEYS = [
	"S3_ENDPOINT",
	"S3_REGION",
	"S3_BUCKET",
	"S3_FORCE_PATH_STYLE",
	"S3_ACCESS_KEY_ID",
	"S3_SECRET_ACCESS_KEY",
] as const;

/** The usage gauges the console reads for a bucket, each read with aggregation `max`. */
export const BUCKET_METRICS = {
	sizeBytes: "rustfs_bucket_usage_usage_bytes",
	objects: "rustfs_bucket_usage_objects_total",
} as const;

/** The newest reading of a gauge, of one resource or of every series; undefined when it has none. */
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

const BINARY_UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];

/** A byte count in binary units, such as "953.7 MiB" or "10 GiB". */
export function formatBinary(bytes: number): string {
	let value = bytes;
	let unit = 0;
	while (value >= 1024 && unit < BINARY_UNITS.length - 1) {
		value /= 1024;
		unit++;
	}
	const text = unit === 0 ? value.toFixed(0) : value.toFixed(1).replace(/\.0$/, "");
	return `${text} ${BINARY_UNITS[unit] ?? ""}`;
}

/** Where S3 clients reach a bucket in an environment; undefined when it has no address there. */
export function bucketAddress(resource: Resource, environmentId: string | undefined): BucketAddress | undefined {
	return resource.domains.find((d) => d.environmentId === environmentId)?.bucketAddress;
}

/** What the bucket's delete dialog and danger zone say it deletes. */
export const BUCKET_DELETE_TEXT = "Deletes the bucket and its objects in every environment. This can't be undone.";

/** The env block of a service that reads every variable of the bucket by reference. */
export function locoYamlSnippet(slug: string): string {
	const ref = (key: string) => `\${{ ${slug}.${key} }}`;
	return [
		"services:",
		"  web:",
		"    env:",
		`      S3_ENDPOINT: ${ref("S3_ENDPOINT")}`,
		`      S3_REGION: ${ref("S3_REGION")}`,
		`      S3_BUCKET: ${ref("S3_BUCKET")}`,
		`      S3_FORCE_PATH_STYLE: ${ref("S3_FORCE_PATH_STYLE")}`,
		`      S3_ACCESS_KEY_ID: ${ref("S3_ACCESS_KEY_ID")}`,
		`      S3_SECRET_ACCESS_KEY: ${ref("S3_SECRET_ACCESS_KEY")}`,
		"",
	].join("\n");
}
