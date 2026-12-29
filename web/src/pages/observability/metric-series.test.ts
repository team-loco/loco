import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricSeriesSchema, RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";
import { seriesColors } from "./series-color";
import { regionalSeries, errorPercentSeries, pathLatencySeries } from "./metric-series";

const regions = ["us-ca-1", "us-va-1", "eu-de-1", "ap-sg-1"];
test("regions keep distinct colors when the discovery order changes", () => {
	const all = seriesColors(regions);
	expect(new Set(all.values()).size).toBe(4);
	expect(seriesColors(regions.toReversed())).toEqual(all);
});
test("error percentages pair resource, region and timestamp without mixing their traffic", () => {
	const point = (value: number) => ({ timestamp: { seconds: 60n }, value });
	const raw = [
		create(MetricSeriesSchema, {
			resourceId: "r",
			labels: { "loco.region": "a" },
			points: [point(100)],
		}),
		create(MetricSeriesSchema, {
			resourceId: "r",
			labels: { "loco.region": "b" },
			points: [point(10)],
		}),
	];
	const colors = seriesColors(["a", "b"]);
	const requests = regionalSeries(raw, new Map(), colors);
	const errors = regionalSeries(
		[
			create(MetricSeriesSchema, {
				resourceId: "r",
				labels: { "loco.region": "b" },
				points: [point(2)],
			}),
		],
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
		create(RequestMetricBucketSchema, {
			path: `/path/${String(i)}`,
			region: "a",
		}),
	);
	expect(new Set(pathLatencySeries(manyPaths, "p95").map((s) => s.color)).size).toBe(8);
	expect(series[0]?.color).not.toBe(series[1]?.color);
	expect(series[1]?.color).toBe(series[2]?.color);
	expect(series[1]?.dash).not.toBe(series[2]?.dash);
	expect(pathLatencySeries(buckets.toReversed(), "p95")).toEqual(series);
});
test("up to eight names in one chart all get different colors", () => {
	const names = ["/", "/favicon.ico", "/api/cart", "/login", "/static/app.js", "/health", "/search", "/about"];
	expect(new Set(seriesColors(names).values()).size).toBe(8);
	expect(new Set(seriesColors(names.slice(0, 5)).values()).size).toBe(5);
});
test("names whose hashes collide still get different colors", () => {
	const hashed = Array.from({ length: 200 }, (_, i) => `/p${String(i)}`);
	const first = hashed.find((a) =>
		hashed.some((b) => a !== b && seriesColors([a]).get(a) === seriesColors([b]).get(b)),
	)!;
	const second = hashed.find((b) => b !== first && seriesColors([b]).get(b) === seriesColors([first]).get(first))!;
	const both = seriesColors([first, second]);
	expect(both.get(first)).not.toBe(both.get(second));
});
test("a name keeps its color when other names appear, unless it collides with one", () => {
	const alone = seriesColors(["/products"]).get("/products");
	const crowd = ["/", "/favicon.ico", "/login", "/products"].filter(
		(name) => name === "/products" || seriesColors([name]).get(name) !== alone,
	);
	expect(seriesColors(crowd).get("/products")).toBe(alone);
	const buckets = ["/products", ...crowd].map((path) => create(RequestMetricBucketSchema, { path, region: "a" }));
	const colorOf = (rows: typeof buckets) => pathLatencySeries(rows, "p95").find((s) => s.name === "/products")?.color;
	expect(colorOf(buckets.slice(0, 1))).toBe(colorOf(buckets));
});
test("more series than palette slots wrap", () => {
	const names = Array.from({ length: 10 }, (_, i) => `/p${String(i)}`);
	const colors = seriesColors(names);
	expect(new Set(colors.values()).size).toBe(8);
	expect(colors.size).toBe(10);
});
