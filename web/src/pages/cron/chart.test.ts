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

import {
	bucketMarks,
	chartSlots,
	countNotes,
	durationAxis,
	durationNote,
	runKind,
	runStats,
	timeTicks,
	type RunMark,
} from "./chart";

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
		index: 0,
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

describe("chartSlots", () => {
	const mark = (index: number, kind: RunMark["kind"], durationMs: number): RunMark => ({
		id: `r${index.toString()}`,
		index,
		atMs: START,
		runAtMs: START,
		durationMs,
		longestMs: durationMs,
		kind,
		counts: create(CronRunCountsSchema, { succeeded: 1 }),
	});

	test("gives every bucket a column and puts each bar in its own", () => {
		const slots = chartSlots([mark(2, "ok", 3000)], 4, 5000);
		expect(slots.map((s) => s.mark?.id)).toEqual([undefined, undefined, "r2", undefined]);
		expect(slots[2]?.barMs).toBe(3000);
		expect(slots[0]?.barMs).toBeUndefined();
	});

	test("draws a missed run as a short stub", () => {
		expect(chartSlots([mark(0, "missed", 0)], 1, 100_000)[0]?.barMs).toBe(3000);
	});
});

describe("timeTicks", () => {
	test("labels whole four-hour steps of a day, each in the bucket it falls in", () => {
		const now = Date.UTC(2026, 0, 14, 13, 0);
		const ticks = timeTicks(now, "24h");
		expect(ticks.map((t) => new Date(t.atMs).getUTCHours())).toEqual([16, 20, 0, 4, 8, 12]);
		expect(ticks.map((t) => t.index)).toEqual([12, 28, 44, 60, 76, 92]);
	});
});
