import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { type MetricSeries, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import {
	USAGE_RANGES,
	type UsageSeries,
	axisIndexes,
	chartScale,
	formatLatency,
	hasTraffic,
	latestGauge,
	usageRows,
} from "./bucket-metrics";

const HOUR = 3_600_000;
const series = (points: [number, number][]): MetricSeries[] => [
	create(MetricSeriesSchema, { points: points.map(([time, value]) => ({ timestamp: timestampFromMs(time), value })) }),
];
const none: UsageSeries = {
	requests: undefined,
	clientErrors: undefined,
	serverErrors: undefined,
	p50: undefined,
	p95: undefined,
	bytesOut: undefined,
	bytesIn: undefined,
};

test("each range holds the bars the design draws", () => {
	expect(USAGE_RANGES.map((r) => r.spanMs / r.stepMs)).toEqual([48, 84, 60]);
});

test("rows cover the whole window, with counts of requests by outcome", () => {
	const window = { startMs: 10 * HOUR, endMs: 14 * HOUR };
	const rows = usageRows(
		{
			...none,
			requests: series([[11 * HOUR, 0.01]]),
			clientErrors: series([[11 * HOUR, 0.001]]),
			serverErrors: series([[11 * HOUR, 0.002]]),
			p95: series([[11 * HOUR, 40]]),
			bytesOut: series([[12 * HOUR, 1]]),
		},
		HOUR,
		window,
	);
	expect(rows.map((r) => r.time)).toEqual([10, 11, 12, 13].map((h) => h * HOUR));
	expect(rows[1]).toMatchObject({ ok: 36 - 3.6 - 7.2, clientErrors: 3.6, serverErrors: 7.2, p95: 40, p50: undefined });
	expect(rows[0]).toMatchObject({ ok: 0, bytesOut: 0 });
	expect(rows[2]?.bytesOut).toBe(3600);
});

test("errors above the total leave no negative ok count", () => {
	const rows = usageRows({ ...none, requests: series([[0, 1]]), serverErrors: series([[0, 2]]) }, HOUR, {
		startMs: 0,
		endMs: HOUR,
	});
	expect(rows[0]?.ok).toBe(0);
});

test("a step that starts before the window is left out, and the last step counts only the part inside it", () => {
	const rows = usageRows(
		{
			...none,
			requests: series([
				[0, 1],
				[HOUR, 1],
				[2 * HOUR, 1],
			]),
		},
		HOUR,
		{
			startMs: HOUR / 2,
			endMs: 2.5 * HOUR,
		},
	);
	expect(rows.map((r) => r.ok)).toEqual([3600, 1800]);
});

test("each range draws its bars from a window that is not aligned to its steps", () => {
	for (const range of USAGE_RANGES) {
		const endMs = 1_800_000_123_456;
		const rows = usageRows(none, range.stepMs, { startMs: endMs - range.spanMs, endMs });
		expect(rows).toHaveLength(range.spanMs / range.stepMs);
	}
});

test("no series means no traffic", () => {
	expect(hasTraffic(usageRows(none, HOUR, { startMs: 0, endMs: 3 * HOUR }))).toBe(false);
	expect(hasTraffic(usageRows({ ...none, p50: series([[0, 5]]) }, HOUR, { startMs: 0, endMs: HOUR }))).toBe(true);
});

test("four axis labels spread over the rows", () => {
	expect(axisIndexes(84)).toEqual([0, 28, 55, 83]);
	expect(axisIndexes(2)).toEqual([0, 1]);
});

test("the scale tops at a round number above the peak", () => {
	expect(chartScale(0)).toEqual({ top: 2, ticks: [0, 1, 2] });
	expect(chartScale(37)).toEqual({ top: 40, ticks: [0, 20, 40] });
	expect(chartScale(1200)).toEqual({ top: 2000, ticks: [0, 1000, 2000] });
	expect(chartScale(0.9).top).toBeCloseTo(1);
});

test("latency reads in milliseconds, then seconds", () => {
	expect(formatLatency(4.25)).toBe("4.3ms");
	expect(formatLatency(42)).toBe("42ms");
	expect(formatLatency(0)).toBe("0ms");
	expect(formatLatency(1200)).toBe("1.2s");
});

test("a gauge reads its newest point", () => {
	expect(
		latestGauge(
			series([
				[2, 20],
				[1, 10],
			]),
		),
	).toBe(20);
	expect(latestGauge(undefined)).toBeUndefined();
	expect(latestGauge([])).toBeUndefined();
});
