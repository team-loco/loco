import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { MetricPointSchema, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";
import { ResourceMetric } from "@gen/loco/user/v1/preferences_pb";
import { describe, expect, test } from "bun:test";

import { CHART_METRICS, currentLimit, currentValue, limitPoints, usagePoints } from "./resource-chart";

function series(region: string, ...values: [number, number][]) {
	const labels: Record<string, string> = region === "" ? {} : { "loco.region": region };
	const points = values.map(([t, value]) => create(MetricPointSchema, { timestamp: timestampFromMs(t), value }));
	return create(MetricSeriesSchema, { labels, points });
}

describe("a resource chart's lines", () => {
	test("errors are the share of requests that failed, zero where only requests were counted", () => {
		const requests = series("", [1000, 20], [2000, 10]);
		const failed = series("", [1000, 5]);
		expect(usagePoints(CHART_METRICS[ResourceMetric.ERRORS], [[requests], [failed]])).toEqual([
			{ t: 1000, v: 25 },
			{ t: 2000, v: 0 },
		]);
	});

	test("a limit shows only while every region that reports one agrees", () => {
		const metric = CHART_METRICS[ResourceMetric.CPU];
		const regions = [series("east", [1000, 2], [2000, 2]), series("west", [1000, 2], [2000, 4])];
		expect(limitPoints(metric, regions)).toEqual([{ t: 1000, v: 2 }]);
		expect(currentLimit(metric, regions, 2000, 60_000)).toBeUndefined();
		const agreeing = [series("east", [1000, 2]), series("west", [1000, 2])];
		expect(currentLimit(metric, agreeing, 2000, 60_000)).toBe(2);
		expect(currentLimit(metric, agreeing, 600_000, 60_000)).toBeUndefined();
	});

	test("a line that stopped has no current value", () => {
		const line = [{ t: 1000, v: 3 }];
		expect(currentValue(line, 2000, 60_000)).toBe(3);
		expect(currentValue(line, 600_000, 60_000)).toBeUndefined();
		expect(currentValue([], 2000, 60_000)).toBeUndefined();
	});
});
