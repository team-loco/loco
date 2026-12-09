import { expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { MetricPointSchema, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import { latestGauge, locoYamlSnippet, ttfbMillis } from "./bucket";

test("the loco.yaml snippet refers to every variable and copies no value", () => {
	expect(locoYamlSnippet("uploads")).toBe(`services:
  web:
    env:
      S3_ENDPOINT: \${{ uploads.S3_ENDPOINT }}
      S3_BUCKET: \${{ uploads.S3_BUCKET }}
      AWS_REGION: \${{ uploads.S3_REGION }}
      AWS_ACCESS_KEY_ID: \${{ uploads.S3_ACCESS_KEY_ID }}
      AWS_SECRET_ACCESS_KEY: \${{ uploads.S3_SECRET_ACCESS_KEY }}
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
