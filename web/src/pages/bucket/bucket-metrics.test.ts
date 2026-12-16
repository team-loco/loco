import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	type MetricSeries,
	MetricSeriesSchema,
	type RequestMetricBucket,
	RequestMetricBucketSchema,
} from "@gen/loco/observability/v1/observability_pb";

import { USAGE_RANGES, axisIndexes, chartScale, formatLatency, hasUsage, usageRows } from "./bucket-metrics";

const HOUR = 3_600_000;
const gauge = (points: [number, number][]): MetricSeries[] => [
	create(MetricSeriesSchema, { points: points.map(([time, value]) => ({ timestamp: timestampFromMs(time), value })) }),
];
const bucket = (
	time: number,
	fields: {
		requests?: bigint;
		clientErrors?: bigint;
		serverErrors?: bigint;
		bytesIn?: bigint;
		bytesOut?: bigint;
		ttfbP50Millis?: number;
		ttfbP95Millis?: number;
	},
): RequestMetricBucket =>
	create(RequestMetricBucketSchema, {
		timestamp: timestampFromMs(time),
		ttfbP50Millis: Number.NaN,
		ttfbP95Millis: Number.NaN,
		...fields,
	});

test("each range holds the bars the design draws", () => {
	expect(USAGE_RANGES.map((r) => r.spanMs / r.stepMs)).toEqual([48, 84, 60]);
});

test("rows hold requests by outcome, first byte times, bytes and the stored gauges per step", () => {
	const window = { startMs: 10 * HOUR, endMs: 14 * HOUR };
	const rows = usageRows(
		[
			bucket(11 * HOUR, { requests: 100n, clientErrors: 4n, serverErrors: 6n, ttfbP95Millis: 40 }),
			bucket(12 * HOUR, { bytesOut: 3600n, bytesIn: 5n }),
		],
		gauge([[11 * HOUR, 500]]),
		gauge([[11 * HOUR, 7]]),
		HOUR,
		window,
	);
	expect(rows.map((r) => r.time)).toEqual([10, 11, 12, 13].map((h) => h * HOUR));
	expect(rows[1]).toMatchObject({
		ok: 90,
		clientErrors: 4,
		serverErrors: 6,
		p95: 40,
		p50: undefined,
		sizeBytes: 500,
		objects: 7,
	});
	expect(rows[0]).toMatchObject({ ok: 0, bytesOut: 0, sizeBytes: undefined, objects: undefined });
	expect(rows[2]).toMatchObject({ bytesOut: 3600, bytesIn: 5, p50: undefined });
});

test("regions that share a step add their counts and keep the slowest first byte", () => {
	const rows = usageRows(
		[
			bucket(0, { requests: 2n, bytesIn: 2n, ttfbP50Millis: 5 }),
			bucket(0, { requests: 3n, bytesIn: 3n, ttfbP50Millis: 9 }),
		],
		undefined,
		undefined,
		HOUR,
		{ startMs: 0, endMs: HOUR },
	);
	expect(rows[0]).toMatchObject({ ok: 5, bytesIn: 5, p50: 9 });
});

test("a step that starts before the window is left out", () => {
	const rows = usageRows(
		[0, 1, 2].map((hour) => bucket(hour * HOUR, { requests: 10n })),
		undefined,
		undefined,
		HOUR,
		{ startMs: HOUR / 2, endMs: 2.5 * HOUR },
	);
	expect(rows.map((r) => r.ok)).toEqual([10, 10]);
});

test("each range draws its bars from a window that is not aligned to its steps", () => {
	for (const range of USAGE_RANGES) {
		const endMs = 1_800_000_123_456;
		const rows = usageRows(undefined, undefined, undefined, range.stepMs, { startMs: endMs - range.spanMs, endMs });
		expect(rows).toHaveLength(range.spanMs / range.stepMs);
	}
});

test("no data means no usage, and a stored size or a first byte time is usage", () => {
	const window = { startMs: 0, endMs: HOUR };
	expect(hasUsage(usageRows(undefined, undefined, undefined, HOUR, { startMs: 0, endMs: 3 * HOUR }))).toBe(false);
	expect(hasUsage(usageRows([bucket(0, { ttfbP50Millis: 5 })], undefined, undefined, HOUR, window))).toBe(true);
	expect(hasUsage(usageRows(undefined, gauge([[0, 0]]), undefined, HOUR, window))).toBe(true);
	expect(hasUsage(usageRows([bucket(0, {})], undefined, undefined, HOUR, window))).toBe(false);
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
