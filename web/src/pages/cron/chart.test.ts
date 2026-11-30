import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import {
	CronRunBucketSchema,
	CronRunCountsSchema,
	CronRunOutcome,
	CronRunSchema,
	CronRunStatsSchema,
} from "@gen/loco/deployment/v1/cron_pb";

import { bucketMarks, countNotes, defaultRangeFor, durationAxis, runKind, runStats } from "./chart";

const START = Date.UTC(2026, 0, 14, 12, 0);
const HOUR = 3_600_000;

describe("runKind", () => {
	test("tells a retried success from a clean one", () => {
		expect(runKind(create(CronRunSchema, { outcome: CronRunOutcome.SUCCEEDED, attemptCount: 2 }))).toBe("retry");
		expect(runKind(create(CronRunSchema, { outcome: CronRunOutcome.SUCCEEDED, attemptCount: 1 }))).toBe("ok");
		expect(runKind(create(CronRunSchema, { outcome: CronRunOutcome.TIMED_OUT }))).toBe("fail");
		expect(runKind(create(CronRunSchema, { outcome: CronRunOutcome.MISSED }))).toBe("missed");
	});
});

describe("bucketMarks", () => {
	test("places each bucket in its slice and reads its longest run", () => {
		const bucket = create(CronRunBucketSchema, {
			index: 12,
			counts: create(CronRunCountsSchema, { failed: 1 }),
			longestDuration: { seconds: 90n, nanos: 500_000_000 },
			worstRun: create(CronRunSchema, { id: "r1", outcome: CronRunOutcome.FAILED }),
		});
		const [mark] = bucketMarks([bucket], 24, START, 24 * HOUR);
		expect(mark).toMatchObject({ id: "r1", kind: "fail", durationMs: 90_500, atMs: START + 12.5 * HOUR });
	});

	test("skips a bucket without a run", () => {
		expect(bucketMarks([create(CronRunBucketSchema, { index: 1 })], 24, START, 24 * HOUR)).toEqual([]);
	});
});

describe("countNotes", () => {
	test("names the runs that did not succeed first time", () => {
		expect(countNotes(create(CronRunCountsSchema, { succeeded: 5, failed: 1, timedOut: 1, retried: 2 }))).toEqual([
			"2 failed",
			"2 succeeded on retry",
		]);
	});
});

describe("runStats", () => {
	test("converts the API statistics", () => {
		const stats = create(CronRunStatsSchema, {
			successRate: 0.75,
			medianDuration: { seconds: 42n },
			longestRun: create(CronRunSchema, {
				startedAt: timestampFromMs(START),
				finishedAt: timestampFromMs(START + 57_000),
			}),
		});
		expect(runStats(stats)).toEqual({ successRate: 75, medianMs: 42_000, longestMs: 57_000, longestAtMs: START });
	});

	test("has nothing to say without finished runs", () => {
		expect(runStats(create(CronRunStatsSchema, {})).successRate).toBeUndefined();
		expect(runStats(undefined).medianMs).toBeUndefined();
	});
});

describe("durationAxis", () => {
	test("rounds the top up to a whole step", () => {
		expect(durationAxis(47_000)).toEqual({ ticks: [0, 15_000, 30_000, 45_000, 60_000], maxMs: 60_000 });
		expect(durationAxis(0).maxMs).toBe(5000);
	});
});

describe("defaultRangeFor", () => {
	test("picks the range from how often the schedule fires", () => {
		expect(defaultRangeFor("*/15 * * * *")).toBe("24h");
		expect(defaultRangeFor("0 * * * *")).toBe("7d");
		expect(defaultRangeFor("@hourly")).toBe("7d");
		expect(defaultRangeFor("0 2 * * *")).toBe("30d");
		expect(defaultRangeFor("@daily")).toBe("30d");
	});
});
