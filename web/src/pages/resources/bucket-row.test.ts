import { expect, test } from "bun:test";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { create } from "@bufbuild/protobuf";
import { MetricPointSchema, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import { bucketCellLabels, latencyLabel, latestGauge, objectsLabel, rateLabel, sizeLabel } from "./bucket-row";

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

test("the latest gauge is the newest point of the resource's series", () => {
	const point = (ms: number, value: number) => create(MetricPointSchema, { timestamp: timestampFromMs(ms), value });
	const series = [
		create(MetricSeriesSchema, { resourceId: "a", points: [point(1000, 1), point(3000, 3), point(2000, 2)] }),
		create(MetricSeriesSchema, { resourceId: "b", points: [point(9000, 9)] }),
	];
	expect(latestGauge(series, "a")).toBe(3);
	expect(latestGauge(series, "c")).toBeUndefined();
	expect(latestGauge(undefined, "a")).toBeUndefined();
});
