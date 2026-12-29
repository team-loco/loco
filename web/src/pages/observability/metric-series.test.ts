import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricSeriesSchema, RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";
import { seriesColor } from "./series-color";
import { regionalColors, regionalSeries, errorPercentSeries, pathLatencySeries } from "./metric-series";

const regions = ["us-ca-1", "us-va-1", "eu-de-1", "ap-sg-1"];
test("regions keep distinct colors when the discovery order changes", () => {
	const all = regionalColors(regions);
	expect(new Set(all.values()).size).toBe(4);
	expect(regionalColors(regions.toReversed())).toEqual(all);
});
test("error percentages pair resource, region and timestamp without mixing their traffic", () => {
	const point = (value: number) => ({ timestamp: { seconds: 60n }, value });
	const raw = [
		create(MetricSeriesSchema, { resourceId: "r", labels: { "loco.region": "a" }, points: [point(100)] }),
		create(MetricSeriesSchema, { resourceId: "r", labels: { "loco.region": "b" }, points: [point(10)] }),
	];
	const colors = regionalColors(["a", "b"]);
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
	const series = pathLatencySeries(buckets, "p95");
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
	const series = pathLatencySeries(buckets, "p95");
	const manyPaths = Array.from({ length: 8 }, (_, i) =>
		create(RequestMetricBucketSchema, { path: `/path/${String(i)}`, region: "a" }),
	);
	expect(new Set(pathLatencySeries(manyPaths, "p95").map((s) => s.color)).size).toBe(8);
	expect(series[0]?.color).not.toBe(series[1]?.color);
	expect(series[1]?.color).toBe(series[2]?.color);
	expect(series[1]?.dash).not.toBe(series[2]?.dash);
	expect(pathLatencySeries(buckets.toReversed(), "p95")).toEqual(series);
});
test("series take distinct palette slots in sorted order, and none is the error color", () => {
	const names = ["/", "/favicon.ico", "/api/cart", "/login", "/static/app.js", "/health", "/search", "/about"];
	const colors = regionalColors(names);
	const sorted = names.toSorted();
	const assigned = sorted.map((name) => colors.get(name));
	expect(new Set(assigned).size).toBe(names.length);
	for (const color of assigned) expect(color).toMatch(/^var\(--series-[0-7]\)$/);
	expect(assigned.join()).not.toContain("--err");
	expect(assigned[0]).toBe(seriesColor(0));
	expect(assigned[1]).toBe(seriesColor(1));
});
test("more series than palette slots wrap to the first slots", () => {
	const names = Array.from({ length: 10 }, (_, i) => `/p${String(i)}`);
	const colors = regionalColors(names);
	expect(colors.get("/p8")).toBe(colors.get("/p0"));
	expect(colors.get("/p9")).toBe(colors.get("/p1"));
});
