import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "bun:test";
import { MetricSeriesSchema, RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";
import { msToTimestamp } from "./time";
import {
	changeLabel,
	formatBytes,
	formatCompact,
	latestTraffic,
	sumTotals,
	trafficAxis,
	trafficPoints,
	requestMetricSeries,
	trafficSeries,
	trafficTotals,
	trafficValue,
	windowSeries,
} from "./traffic";

describe("gateway traffic", () => {
	it("joins metrics by resource and bucket without converting rates again", () => {
		const series = (resourceId: string, value: number) =>
			create(MetricSeriesSchema, {
				resourceId,
				points: [{ timestamp: msToTimestamp(60_000), value }],
			});
		const points = trafficPoints([
			[series("a", 10), series("b", 30)],
			[series("a", 2), series("b", 1)],
			[series("a", 1000)],
			[series("a", 190)],
		]);
		expect(latestTraffic(points, "a")).toEqual({
			resourceId: "a",
			time: 60_000,
			requests: 10,
			errors: 2,
			bytes: 1000,
			latency: 190,
		});
	});
	it("keeps missing samples distinct from recorded zero and avoids summing stale buckets", () => {
		expect(latestTraffic([])).toBeUndefined();
		expect(
			latestTraffic([
				{ resourceId: "a", time: 1, requests: 100 },
				{ resourceId: "b", time: 2, requests: 2 },
			])?.requests,
		).toBe(2);
	});
	it("reads each field at its own newest bucket when series end at different times", () => {
		const series = (value: number, ...times: number[]) => [
			create(MetricSeriesSchema, {
				resourceId: "a",
				points: times.map((time) => ({ timestamp: msToTimestamp(time), value })),
			}),
		];
		const points = trafficPoints([series(10, 0, 60_000), series(1, 0, 60_000), series(500, 120_000), series(90, 0)]);
		expect(latestTraffic(points, "a")).toEqual({
			resourceId: "a",
			time: 120_000,
			requests: 10,
			errors: 1,
			bytes: 500,
			latency: 90,
		});
		expect(latestTraffic(points)?.requests).toBe(10);
	});
});

describe("traffic over a range", () => {
	const points = [
		{ resourceId: "a", time: 0, requests: 2, requestCount: 120, errors: 1, errorCount: 60, bytes: 1000 },
		{ resourceId: "b", time: 0, requests: 1, requestCount: 60 },
		{ resourceId: "a", time: 60_000, requests: 4, requestCount: 240, errors: 0, errorCount: 0, bytes: 3000 },
	];
	it("sums recorded counts per resource", () => {
		const totals = trafficTotals(points, "requests", 60_000, { startMs: 0, endMs: 120_000 });
		expect(totals).toEqual(
			new Map([
				["a", 360],
				["b", 60],
			]),
		);
		expect(sumTotals(totals)).toBe(420);
		expect(sumTotals(trafficTotals(points, "bytes", 0, { startMs: 0, endMs: 120_000 }))).toBe(0);
		expect(sumTotals(trafficTotals([], "bytes", 60_000, { startMs: 0, endMs: 120_000 }))).toBeUndefined();
	});
	it("integrates bandwidth in a partial last bucket over the time it covers", () => {
		const stepMs = 1440_000;
		const startMs = 10 * stepMs;
		const endMs = startMs + 911_000;
		const partial = [{ resourceId: "a", time: startMs, bytes: 50 / 911 }];
		expect(sumTotals(trafficTotals(partial, "bytes", stepMs, { startMs: startMs - 5 * stepMs, endMs }))).toBeCloseTo(
			50,
		);
	});
	it("integrates bandwidth in a first bucket that starts before the window over the time inside it", () => {
		const stepMs = 1440_000;
		const startMs = 10 * stepMs + 500_000;
		const clipped = [{ resourceId: "a", time: 10 * stepMs, bytes: 30 / 940 }];
		expect(sumTotals(trafficTotals(clipped, "bytes", stepMs, { startMs, endMs: startMs + 3 * stepMs }))).toBeCloseTo(
			30,
		);
	});
	it("sums buckets across resources in time order", () => {
		expect(trafficSeries(points, "requests")).toEqual([3, 4]);
		expect(trafficSeries(points, "requests", "b")).toEqual([1]);
	});
	it("spans the whole window with zero for buckets without data", () => {
		expect(windowSeries(points, "requests", 60_000, { startMs: 0, endMs: 5 * 60_000 })).toEqual([3, 4, 0, 0, 0]);
	});
	it("labels the change from the prior range", () => {
		expect(changeLabel(110, 100)).toBe("↑ 10%");
		expect(changeLabel(95, 100)).toBe("↓ 5.0%");
		expect(changeLabel(100, 100)).toBe("0%");
		expect(changeLabel(100.01, 100)).toBe("0%");
		expect(changeLabel(99.99, 100)).toBe("0%");
		expect(changeLabel(5, 0)).toBeUndefined();
		expect(changeLabel(undefined, 3)).toBeUndefined();
	});
	it("formats counts and bytes compactly", () => {
		expect([formatCompact(1234), formatCompact(12), formatCompact(50.2)]).toEqual(["1.2K", "12", "50"]);
		expect([formatBytes(512), formatBytes(1_500_000), formatBytes(412_000_000_000)]).toEqual([
			"512 B",
			"1.5 MB",
			"412 GB",
		]);
	});
});

describe("traffic values", () => {
	it("shows small non-zero values as below the smallest shown", () => {
		expect(trafficValue(0, "/s")).toBe("0/s");
		expect(trafficValue(0.004, "/s")).toBe("<0.01/s");
		expect(trafficValue(0.004, " B/s")).toBe("<0.01 B/s");
		expect(trafficValue(0.03, "/s")).toBe("0.03/s");
		expect(trafficValue(undefined, "/s")).toBe("—");
	});

	it("reads a latency from one second up in seconds", () => {
		expect(trafficValue(950, " ms")).toBe("950 ms");
		expect(trafficValue(1200, " ms")).toBe("1.2 s");
		expect(trafficValue(0.004, " ms")).toBe("<0.01 ms");
	});
});

describe("traffic axis", () => {
	it("never repeats a label", () => {
		for (const max of [0, 1e-6, 0.0001, 0.003, 0.03, 0.0301, 0.07, 1, 7.5, 123, 4_500, 2_600_000]) {
			const { ticks, format } = trafficAxis(max, "/s");
			const labels = ticks.map(format);
			expect(new Set(labels).size).toBe(labels.length);
			expect(ticks[0]).toBe(0);
			expect(ticks.at(-1) ?? 0).toBeGreaterThanOrEqual(max);
		}
	});

	it("spaces ticks evenly with decimals where the step needs them", () => {
		const { ticks, format } = trafficAxis(0.03, "/s");
		expect(ticks.map(format)).toEqual(["0/s", "0.01/s", "0.02/s", "0.03/s"]);
	});

	it("labels latency over one second in seconds", () => {
		const { ticks, format } = trafficAxis(2400, " ms");
		expect(ticks.map(format)).toEqual(["0 s", "1 s", "2 s", "3 s"]);
		expect(trafficAxis(800, " ms").ticks.map(trafficAxis(800, " ms").format)).toEqual([
			"0 ms",
			"200 ms",
			"400 ms",
			"600 ms",
			"800 ms",
		]);
	});
});

describe("request event counts", () => {
	it("keeps a late first request at its actual position in the whole-window sparkline", () => {
		const minute = 60_000;
		const window = { startMs: 5_000, endMs: 60 * minute };
		const buckets = [
			create(RequestMetricBucketSchema, { resourceId: "web", timestamp: msToTimestamp(55 * minute), requests: 3n }),
		];
		const rates = requestMetricSeries(buckets, "requests", minute, window, true);
		const points = trafficPoints([rates], buckets);
		const values = trafficSeries(points, "requests", "web");
		expect(values).toHaveLength(60);
		expect(values.slice(0, 55)).toEqual(Array<number>(55).fill(0));
		expect(values[55]).toBe(0.05);
		expect(values.slice(56)).toEqual([0, 0, 0, 0]);
		expect(points[0]?.time).toBe(0);
	});

	it("sums regional request rates and counts for the same resource", () => {
		const window = { startMs: 0, endMs: 60_000 };
		const buckets = ["a", "b"].map((region) =>
			create(RequestMetricBucketSchema, {
				resourceId: "web",
				region,
				timestamp: msToTimestamp(0),
				requests: 3n,
				serverErrors: 1n,
			}),
		);
		const metrics = (["requests", "serverErrors"] as const).map((field) =>
			requestMetricSeries(buckets, field, 60_000, window, true),
		);
		const points = trafficPoints(metrics, buckets);
		expect(latestTraffic(points, "web")?.requests).toBe(0.1);
		expect(sumTotals(trafficTotals(points, "requests", 60_000, window))).toBe(6);
		expect(sumTotals(trafficTotals(points, "errors", 60_000, window))).toBe(2);
	});

	it("shows zero after the last request and sums observed counts without integrating idle buckets", () => {
		const window = { startMs: 0, endMs: 180_000 };
		const buckets = [
			create(RequestMetricBucketSchema, { resourceId: "web", region: "a", timestamp: msToTimestamp(0), requests: 3n }),
		];
		const requests = requestMetricSeries(buckets, "requests", 60_000, window, true);
		expect(requests[0]?.points.map((point) => point.value)).toEqual([0.05, 0, 0]);
		const points = trafficPoints([requests], buckets);
		expect(latestTraffic(points, "web")?.requests).toBe(0);
		expect(sumTotals(trafficTotals(points, "requests", 60_000, window))).toBe(3);
		const bytes = create(MetricSeriesSchema, {
			resourceId: "idle",
			points: [{ timestamp: msToTimestamp(120_000), value: 0 }],
		});
		const idle = trafficPoints([undefined, undefined, [bytes]], []);
		expect(latestTraffic(idle, "idle")?.requests).toBe(0);
		expect(sumTotals(trafficTotals(idle, "requests", 60_000, window))).toBe(0);
		expect(sumTotals(trafficTotals(trafficPoints([], []), "requests", 60_000, window))).toBeUndefined();
	});

	it("keeps counts whole at both partial window edges and derives rates from those counts", () => {
		const window = { startMs: 7_000, endMs: 113_000 };
		const buckets = [
			create(RequestMetricBucketSchema, {
				resourceId: "web",
				region: "a",
				timestamp: msToTimestamp(0),
				requests: 3n,
				serverErrors: 1n,
			}),
			create(RequestMetricBucketSchema, {
				resourceId: "web",
				region: "a",
				timestamp: msToTimestamp(60_000),
				requests: 2n,
				serverErrors: 0n,
			}),
		];
		const counts = requestMetricSeries(buckets, "requests", 60_000, window, false);
		expect(counts[0]?.points.map((point) => point.value)).toEqual([3, 2]);
		const requests = requestMetricSeries(buckets, "requests", 60_000, window, true);
		const errors = requestMetricSeries(buckets, "serverErrors", 60_000, window, true);
		expect(requests[0]?.points.map((point) => point.value)).toEqual([3 / 53, 2 / 53]);
		const points = trafficPoints([requests, errors], buckets);
		expect(sumTotals(trafficTotals(points, "requests", 60_000, window))).toBe(5);
		expect(sumTotals(trafficTotals(points, "errors", 60_000, window))).toBe(1);
	});
});
