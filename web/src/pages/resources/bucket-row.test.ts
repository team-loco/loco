import { expect, test } from "bun:test";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { create } from "@bufbuild/protobuf";
import {
	MetricPointSchema,
	MetricSeriesSchema,
	RequestMetricBucketSchema,
} from "@gen/loco/observability/v1/observability_pb";

import {
	bucketCellLabels,
	latencyLabel,
	latestP95,
	objectsLabel,
	rateLabel,
	requestRates,
	sizeLabel,
} from "./bucket-row";

const usage = { sizeBytes: 13_300_000_000, objects: 48_210, requests: [], p95Ms: 63 };

test("a bucket's size and objects read like the design", () => {
	expect(sizeLabel(usage)).toBe("13.3 GB");
	expect(objectsLabel(usage)).toBe("48,210 objects");
	expect(objectsLabel({ ...usage, objects: 1 })).toBe("1 object");
	expect(latencyLabel(usage)).toBe("63ms");
});

test("what is not known shows a dash or nothing", () => {
	const unknown = { sizeBytes: undefined, objects: undefined, requests: [], p95Ms: undefined };
	expect(sizeLabel(unknown)).toBe("—");
	expect(sizeLabel(undefined)).toBe("—");
	expect(objectsLabel(unknown)).toBe("");
	expect(latencyLabel(unknown)).toBe("—");
	expect(rateLabel([])).toBe("—");
});

test("the request rate is per second from one a second, per minute below", () => {
	expect(rateLabel([3, 44.6])).toBe("45/s");
	expect(rateLabel([0.5])).toBe("30/min");
	expect(rateLabel([0])).toBe("<1/min");
	expect(rateLabel([1234])).toBe("1,234/s");
});

test("a list cell tags the size and summarises objects and region", () => {
	expect(bucketCellLabels(usage, "us-east-1")).toEqual({ tag: "13.3 GB", summary: "48,210 objects, us-east-1" });
	expect(bucketCellLabels(undefined, "us-east-1")).toEqual({ tag: "—", summary: "us-east-1" });
});

const point = (ms: number, value: number) => create(MetricPointSchema, { timestamp: timestampFromMs(ms), value });

test("the request rate of a resource adds its outcomes up by time, oldest first", () => {
	const series = [
		create(MetricSeriesSchema, {
			resourceId: "a",
			labels: { outcome: "2xx" },
			points: [point(2000, 2), point(1000, 1)],
		}),
		create(MetricSeriesSchema, { resourceId: "a", labels: { outcome: "5xx" }, points: [point(2000, 0.5)] }),
		create(MetricSeriesSchema, { resourceId: "b", points: [point(1000, 9)] }),
	];
	expect(requestRates(series, "a")).toEqual([1, 2.5]);
	expect(requestRates(undefined, "a")).toEqual([]);
});

test("the p95 is the newest first byte time that exists", () => {
	const bucket = (ms: number, ttfbP95Millis: number, resourceId = "b1") =>
		create(RequestMetricBucketSchema, { resourceId, timestamp: timestampFromMs(ms), ttfbP95Millis });
	expect(latestP95([bucket(1000, 10), bucket(2000, 20), bucket(3000, Number.NaN)], "b1")).toBe(20);
	expect(latestP95([bucket(1000, Number.NaN)], "b1")).toBeUndefined();
	expect(latestP95(undefined, "b1")).toBeUndefined();
	expect(latestP95([bucket(1000, 10, "b2")], "b1")).toBeUndefined();
});
