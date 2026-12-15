import { expect, test } from "bun:test";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { create } from "@bufbuild/protobuf";
import { RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";

import { latencyLabel, latestP95, objectsLabel, rateLabel, requestRates, sizeLabel } from "./bucket-row";

const usage = { sizeBytes: 13_300_000_000, objects: 48_210, requests: [], p95Ms: 63 };

test("a bucket's size and objects read like the design", () => {
	expect(sizeLabel(usage)).toBe("12.4 GiB");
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

const requestBucket = (ms: number, requests: bigint, resourceId = "a") =>
	create(RequestMetricBucketSchema, { resourceId, timestamp: timestampFromMs(ms), requests });

test("the request rate of a resource adds its regions up by time and divides by the interval, oldest first", () => {
	const buckets = [
		requestBucket(120_000, 120n),
		requestBucket(60_000, 60n),
		requestBucket(120_000, 60n),
		requestBucket(60_000, 900n, "b"),
	];
	const window = { endMs: 125_000, spanMs: 180_000 };
	expect(requestRates(buckets, "a", 60, window)).toEqual([0, 1, 3]);
	expect(requestRates(undefined, "a", 60, window)).toEqual([]);
});

test("intervals without requests count as zero, so a burst followed by silence reads as idle", () => {
	const window = { endMs: 430_000, spanMs: 300_000 };
	const rates = requestRates([requestBucket(300_000, 600n)], "a", 60, window);
	expect(rates).toEqual([0, 0, 10, 0, 0]);
	expect(rateLabel(rates)).toBe("<1/min");
});

test("the p95 is the newest first byte time that exists", () => {
	const bucket = (ms: number, ttfbP95Millis: number, resourceId = "b1") =>
		create(RequestMetricBucketSchema, { resourceId, timestamp: timestampFromMs(ms), ttfbP95Millis });
	expect(latestP95([bucket(1000, 10), bucket(2000, 20), bucket(3000, Number.NaN)], "b1")).toBe(20);
	expect(latestP95([bucket(1000, Number.NaN)], "b1")).toBeUndefined();
	expect(latestP95(undefined, "b1")).toBeUndefined();
	expect(latestP95([bucket(1000, 10, "b2")], "b1")).toBeUndefined();
});
