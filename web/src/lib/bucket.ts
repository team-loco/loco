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

/** A byte count in binary units, as the size limit is set, such as "953.7 MiB" or "10 GiB". */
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

const SIZE_UNITS = { Mi: 2n ** 20n, Gi: 2n ** 30n, Ti: 2n ** 40n } as const;
const SIZE_TEXT = /^(\d{1,6})(Mi|Gi|Ti)$/;

/** A size limit as loco.yaml writes it: whole Mi, Gi or Ti above zero, up to six digits, such as 500Mi, 10Gi or 2Ti; null for other text. */
export function parseMaxSize(text: string): bigint | null {
	const match = SIZE_TEXT.exec(text.trim());
	const unit = match?.[2] as keyof typeof SIZE_UNITS | undefined;
	const bytes = match === null || unit === undefined ? 0n : BigInt(match[1] ?? "0") * SIZE_UNITS[unit];
	return bytes === 0n ? null : bytes;
}

/** A size limit as the field shows it: loco.yaml's text when the size is whole in a unit, else readable. */
export function maxSizeText(bytes: bigint | undefined): string {
	if (bytes === undefined) return "";
	for (const unit of ["Ti", "Gi", "Mi"] as const) {
		const size = SIZE_UNITS[unit];
		if (bytes % size === 0n && bytes / size <= 999_999n) return `${bytes / size}${unit}`;
	}
	return formatBinary(Number(bytes));
}

/** The bucket's address under its region's app domain, `<name>.s3.<region>.<apps domain>`, as a URL; null when it has none. */
export function bucketAddress(domain: string | null): string | null {
	return domain === null ? null : `https://${domain}`;
}

/** The region's S3 endpoint, `s3.<region>.<apps domain>`, which is the bucket's address without the bucket's name. */
export function regionEndpoint(domain: string | null): string | null {
	const dot = domain?.indexOf(".") ?? -1;
	return domain === null || dot < 0 ? null : `https://${domain.slice(dot + 1)}`;
}

/** The region's S3 endpoint a client connects to: the bucket's S3_ENDPOINT output when its outputs are loaded, else its address without the bucket's name. */
export function s3Endpoint(outputs: readonly { key: string; value: string }[], domain: string | null): string | null {
	const output = outputs.find((o) => o.key === "S3_ENDPOINT")?.value ?? "";
	return output === "" ? regionEndpoint(domain) : output;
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
		`      S3_ACCESS_KEY_ID: ${ref("S3_ACCESS_KEY_ID")}`,
		`      S3_SECRET_ACCESS_KEY: ${ref("S3_SECRET_ACCESS_KEY")}`,
		"",
	].join("\n");
}
