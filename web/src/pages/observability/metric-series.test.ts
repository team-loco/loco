import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricSeriesSchema, RequestMetricBucketSchema } from "@gen/loco/observability/v1/observability_pb";
import {
	regionalColors,
	regionalSeries,
	errorPercentSeries,
	pathLatencySeries,
	requestTotalSeries,
} from "./metric-series";

const regions = ["us-ca-1", "us-va-1", "eu-de-1", "ap-sg-1"];
test("regions keep distinct colors when the selection or discovery order changes", () => {
	const all = regionalColors(regions);
	expect(new Set(all.values()).size).toBe(4);
	expect(regionalColors([regions[1]!]).get(regions[1]!)).toBe(all.get(regions[1]!));
	expect(regionalColors(regions.toReversed())).toEqual(all);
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
	const colors = regionalColors(["a", "b"]);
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
	expect(series[0]?.name).toBe("/café/123 · a");
});

test("path colors distinguish paths while line styles distinguish regions", () => {
	const buckets = [
		create(RequestMetricBucketSchema, { path: "/products", region: "a" }),
		create(RequestMetricBucketSchema, { path: "/cart", region: "a" }),
		create(RequestMetricBucketSchema, { path: "/products", region: "b" }),
	];
	const series = pathLatencySeries(buckets, "p95");
	expect(pathLatencySeries(buckets.slice(0, 1), "p95")[0]?.color).toBe(series[1]?.color);
	const manyPaths = Array.from({ length: 9 }, (_, i) =>
		create(RequestMetricBucketSchema, { path: `/path/${String(i)}`, region: "a" }),
	);
	expect(new Set(pathLatencySeries(manyPaths, "p95").map((s) => s.color)).size).toBe(9);
	expect(series[0]?.color).not.toBe(series[1]?.color);
	expect(series[1]?.color).toBe(series[2]?.color);
	expect(series[1]?.dash).not.toBe(series[2]?.dash);
	expect(pathLatencySeries(buckets.toReversed(), "p95")).toEqual(series);
});

test("request totals use the query interval across resources, regions and missing samples", () => {
	const rates = regionalSeries(
		[
			create(MetricSeriesSchema, {
				resourceId: "web",
				labels: { "loco.region": "a" },
				points: [
					{ timestamp: { seconds: 60n }, value: 2 },
					{ timestamp: { seconds: 180n }, value: 0.5 },
				],
			}),
			create(MetricSeriesSchema, {
				resourceId: "api",
				labels: { "loco.region": "b" },
				points: [{ timestamp: { seconds: 60n }, value: 0 }],
			}),
		],
		new Map(),
		regionalColors(["a", "b"]),
	);
	const totals = requestTotalSeries(rates, 30);
	expect(totals[0]?.points).toEqual([
		{ t: 60_000, v: 60 },
		{ t: 180_000, v: 15 },
	]);
	expect(totals[1]?.points).toEqual([{ t: 60_000, v: 0 }]);
	expect(totals.flatMap((entry) => entry.points).reduce((sum, point) => sum + point.v, 0)).toBe(75);
	expect(rates[0]?.points[0]?.v).toBe(2);
	expect(requestTotalSeries(rates, 60)[0]?.points[0]?.v).toBe(120);
});
