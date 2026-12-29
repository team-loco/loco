import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricSeriesSchema, RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";
import { seriesColor } from "./series-color";
import { regionalSeries, errorPercentSeries, pathLatencySeries } from "./metric-series";

test("error percentages pair resource, region and timestamp without mixing their traffic", () => {
	const point = (value: number) => ({ timestamp: { seconds: 60n }, value });
	const raw = [
		create(MetricSeriesSchema, { resourceId: "r", labels: { "loco.region": "a" }, points: [point(100)] }),
		create(MetricSeriesSchema, { resourceId: "r", labels: { "loco.region": "b" }, points: [point(10)] }),
	];
	const colors = new Map([
		["a", seriesColor(0)],
		["b", seriesColor(1)],
	]);
	const requests = regionalSeries(raw, new Map(), colors);
	const errors = regionalSeries(
		[create(MetricSeriesSchema, { resourceId: "r", labels: { "loco.region": "b" }, points: [point(2)] })],
		new Map(),
		colors,
	);
	expect(errorPercentSeries(requests, errors).map((s) => s.points[0]?.v)).toEqual([0, 20]);
});
test("literal Unicode paths remain separate across regions and percentiles", () => {
	const buckets = [
		create(RequestMetricBucketSchema, {
			region: "a",
			path: "/café/123",
			timestamp: { seconds: 60n },
			p50Millis: 10,
			p95Millis: 50,
		}),
		create(RequestMetricBucketSchema, {
			region: "b",
			path: "/café/123",
			timestamp: { seconds: 60n },
			p50Millis: 20,
			p95Millis: 90,
		}),
	];
	const series = pathLatencySeries(buckets, "p95", new Map([["/café/123", seriesColor(0)]]));
	expect(series.map((s) => s.points[0]?.v)).toEqual([50, 90]);
	expect(new Set(series.map((s) => s.key)).size).toBe(2);
	expect(series[0]?.name).toBe("/café/123");
	expect(series[0]?.group).toBe("a");
});

test("path colors distinguish paths while line styles distinguish regions", () => {
	const buckets = [
		create(RequestMetricBucketSchema, { path: "/products", region: "a" }),
		create(RequestMetricBucketSchema, { path: "/cart", region: "a" }),
		create(RequestMetricBucketSchema, { path: "/products", region: "b" }),
	];
	const colors = new Map([
		["/products", seriesColor(0)],
		["/cart", seriesColor(1)],
	]);
	const series = pathLatencySeries(buckets, "p95", colors);
	expect(series[0]?.color).not.toBe(series[1]?.color);
	expect(series[1]?.color).toBe(series[2]?.color);
	expect(series[1]?.dash).not.toBe(series[2]?.dash);
	expect(pathLatencySeries(buckets.toReversed(), "p95", colors)).toEqual(series);
});
