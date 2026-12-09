import type { BucketSpec } from "@gen/loco/deployment/v1/bucket_pb";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { resourceConfiguration } from "@/lib/resource-regions";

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
	requests: "cluster.upstream_rq_completed",
	requestsByClass: "cluster.upstream_rq_xx",
	latency: "cluster.upstream_rq_time",
	bytesOut: "cluster.upstream_cx_rx_bytes_total",
	bytesIn: "cluster.upstream_cx_tx_bytes_total",
} as const;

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
