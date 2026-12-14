import { expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { MetricPointSchema, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import {
	bucketAddress,
	formatBinary,
	latestGauge,
	locoYamlSnippet,
	maxSizeText,
	parseMaxSize,
	regionEndpoint,
	s3Endpoint,
	ttfbMillis,
} from "./bucket";

test("the loco.yaml snippet refers to every variable and copies no value", () => {
	expect(locoYamlSnippet("uploads")).toBe(`services:
  web:
    env:
      S3_ENDPOINT: \${{ uploads.S3_ENDPOINT }}
      S3_REGION: \${{ uploads.S3_REGION }}
      S3_BUCKET: \${{ uploads.S3_BUCKET }}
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

test("a bucket's address is its URL and the region's endpoint is that address without the bucket's name", () => {
	const domain = "uploads-3fa1.s3.us-ca-1.apps.example.test";
	expect(bucketAddress(domain)).toBe("https://uploads-3fa1.s3.us-ca-1.apps.example.test");
	expect(regionEndpoint(domain)).toBe("https://s3.us-ca-1.apps.example.test");
	expect(bucketAddress(null)).toBeNull();
	expect(regionEndpoint(null)).toBeNull();
});

test("a size limit is whole Mi, Gi or Ti of at most six digits", () => {
	expect(parseMaxSize("10Gi")).toBe(10n * 2n ** 30n);
	expect(parseMaxSize(" 500Mi ")).toBe(500n * 2n ** 20n);
	expect(parseMaxSize("2Ti")).toBe(2n * 2n ** 40n);
	for (const text of ["", "0Gi", "0Mi", "10", "10G", "1.5Gi", "10gi", "1000000Gi", "-1Gi", "10GiB"])
		expect(parseMaxSize(text)).toBeNull();
});

test("a size limit shows in the largest unit that holds it whole", () => {
	expect(maxSizeText(undefined)).toBe("");
	expect(maxSizeText(10n * 2n ** 30n)).toBe("10Gi");
	expect(maxSizeText(1024n * 2n ** 20n)).toBe("1Gi");
	expect(maxSizeText(500n * 2n ** 20n)).toBe("500Mi");
	expect(maxSizeText(1000n * 1000n * 1000n)).toBe("953.7 MiB");
});

test("stored bytes read in binary units like the limit", () => {
	expect(formatBinary(0)).toBe("0 B");
	expect(formatBinary(1536)).toBe("1.5 KiB");
	expect(formatBinary(10 * 2 ** 30)).toBe("10 GiB");
	expect(formatBinary(1_000_000_000)).toBe("953.7 MiB");
});

test("the endpoint is the S3_ENDPOINT output, else the bucket's address without its name", () => {
	const outputs = [{ key: "S3_ENDPOINT", value: "https://s3.us-ca-1.example.test" }];
	expect(s3Endpoint(outputs, "uploads-3fa1.s3.us-ca-1.example.test")).toBe("https://s3.us-ca-1.example.test");
	expect(s3Endpoint([], "uploads-3fa1.s3.us-ca-1.example.test")).toBe("https://s3.us-ca-1.example.test");
	expect(s3Endpoint([{ key: "S3_ENDPOINT", value: "" }], null)).toBeNull();
});
