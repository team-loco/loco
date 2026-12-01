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

import { bucketMarks, countNotes, durationAxis, durationNote, runKind, runStats, type RunMark } from "./chart";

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
	test("places each bucket in its slice and reads its median and longest runs", () => {
		const bucket = create(CronRunBucketSchema, {
			index: 12,
			counts: create(CronRunCountsSchema, { failed: 1 }),
			medianDuration: { seconds: 20n },
			longestDuration: { seconds: 90n, nanos: 500_000_000 },
			worstRun: create(CronRunSchema, {
				id: "r1",
				outcome: CronRunOutcome.FAILED,
				startedAt: timestampFromMs(START + 12 * HOUR + 7 * 60_000),
			}),
		});
		const [mark] = bucketMarks([bucket], 24, START, 24 * HOUR);
		expect(mark).toMatchObject({
			id: "r1",
			kind: "fail",
			durationMs: 20_000,
			longestMs: 90_500,
			atMs: START + 12.5 * HOUR,
			runAtMs: START + 12 * HOUR + 7 * 60_000,
		});
	});

	test("skips a bucket without a run", () => {
		expect(bucketMarks([create(CronRunBucketSchema, { index: 1 })], 24, START, 24 * HOUR)).toEqual([]);
	});
});

describe("durationNote", () => {
	const mark = (counts: object): RunMark => ({
		id: "r1",
		atMs: START,
		runAtMs: START,
		durationMs: 42_000,
		longestMs: 300_000,
		kind: "ok",
		counts: create(CronRunCountsSchema, counts),
	});

	test("names the median and longest of a slice with finished runs", () => {
		expect(durationNote(mark({ succeeded: 2, canceled: 1 }))).toBe("median 42s, longest 5m 00s");
	});

	test("gives only the duration of a slice without finished runs", () => {
		expect(durationNote(mark({ active: 1, canceled: 1 }))).toBe("42s");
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

describe("bar height", () => {
	test("a 3s run stands at 60% of a 5s axis", () => {
		const bucket = (seconds: number) =>
			create(CronRunBucketSchema, {
				index: 0,
				counts: create(CronRunCountsSchema, { succeeded: 1 }),
				medianDuration: { seconds: BigInt(seconds), nanos: 0 },
				longestDuration: { seconds: BigInt(seconds), nanos: 0 },
				worstRun: create(CronRunSchema, {
					id: "r",
					outcome: CronRunOutcome.SUCCEEDED,
					startedAt: timestampFromMs(START),
				}),
			});
		const marks = bucketMarks([bucket(3), bucket(5)], 24, START, 24 * HOUR);
		const axis = durationAxis(Math.max(...marks.map((m) => m.durationMs)));
		expect(axis.maxMs).toBe(5000);
		expect((marks[0]?.durationMs ?? 0) / axis.maxMs).toBeCloseTo(0.6);
	});
});
