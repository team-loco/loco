import { expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { MetricPointSchema, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";
import { ResourceSchema } from "@gen/loco/resource/v1/resource_pb";

import { bucketAddress, formatBinary, latestGauge, locoYamlSnippet, ttfbMillis } from "./bucket";

test("the loco.yaml snippet refers to every variable and copies no value", () => {
	expect(locoYamlSnippet("uploads")).toBe(`services:
  web:
    env:
      S3_ENDPOINT: \${{ uploads.S3_ENDPOINT }}
      S3_REGION: \${{ uploads.S3_REGION }}
      S3_BUCKET: \${{ uploads.S3_BUCKET }}
      S3_FORCE_PATH_STYLE: \${{ uploads.S3_FORCE_PATH_STYLE }}
      S3_ACCESS_KEY_ID: \${{ uploads.S3_ACCESS_KEY_ID }}
      S3_SECRET_ACCESS_KEY: \${{ uploads.S3_SECRET_ACCESS_KEY }}
`);
});

test("the latest gauge is the newest point of the resource's series", () => {
	const point = (ms: number, value: number) => create(MetricPointSchema, { timestamp: timestampFromMs(ms), value });
	const series = [
		create(MetricSeriesSchema, { resourceId: "a", points: [point(1000, 1), point(3000, 3), point(2000, 2)] }),
		create(MetricSeriesSchema, { resourceId: "b", points: [point(9000, 9)] }),
	];
	expect(latestGauge(series, "a")).toBe(3);
	expect(latestGauge(series, "c")).toBeUndefined();
	expect(latestGauge(series)).toBe(9);
	expect(latestGauge(undefined, "a")).toBeUndefined();
});

test("a first byte time that is not a number is missing", () => {
	expect(ttfbMillis(Number.NaN)).toBeUndefined();
	expect(ttfbMillis(0)).toBe(0);
});

test("stored bytes read in binary units", () => {
	expect(formatBinary(0)).toBe("0 B");
	expect(formatBinary(1536)).toBe("1.5 KiB");
	expect(formatBinary(10 * 2 ** 30)).toBe("10 GiB");
	expect(formatBinary(1_000_000_000)).toBe("953.7 MiB");
});

test("a bucket's address is the one the API gives its environment", () => {
	const resource = create(ResourceSchema, {
		domains: [
			{
				environmentId: "env-1",
				bucketAddress: { endpoint: "https://s3.example.test", url: "https://s3.example.test/a" },
			},
			{
				environmentId: "env-2",
				bucketAddress: { endpoint: "https://s3.example.test", url: "https://s3.example.test/b" },
			},
		],
	});
	expect(bucketAddress(resource, "env-2")?.url).toBe("https://s3.example.test/b");
	expect(bucketAddress(resource, "env-3")).toBeUndefined();
});
