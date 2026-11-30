import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import { CronRunOutcome, CronRunSchema, type CronRun } from "@gen/loco/deployment/v1/cron_pb";

import { chartMarks, defaultRange, durationAxis, runKind, runStats } from "./chart";

const NOW = Date.UTC(2026, 0, 15, 12, 0);
const HOUR = 3_600_000;

function run(id: string, hoursAgo: number, seconds: number, outcome: CronRunOutcome, attempts = 1): CronRun {
	const started = NOW - hoursAgo * HOUR;
	return create(CronRunSchema, {
		id,
		outcome,
		attemptCount: attempts,
		scheduledAt: timestampFromMs(started),
		startedAt: timestampFromMs(started),
		finishedAt: timestampFromMs(started + seconds * 1000),
	});
}

describe("runKind", () => {
	test("tells a retried success from a clean one", () => {
		expect(runKind(run("a", 1, 5, CronRunOutcome.SUCCEEDED, 2))).toBe("retry");
		expect(runKind(run("b", 1, 5, CronRunOutcome.SUCCEEDED))).toBe("ok");
		expect(runKind(run("c", 1, 5, CronRunOutcome.TIMED_OUT))).toBe("fail");
		expect(runKind(run("d", 1, 5, CronRunOutcome.MISSED))).toBe("missed");
	});
});

describe("chartMarks", () => {
	test("keeps one bar per run inside the range, oldest first", () => {
		const runs = [
			run("new", 1, 30, CronRunOutcome.SUCCEEDED),
			run("old", 5, 60, CronRunOutcome.FAILED),
			run("gone", 30, 60, CronRunOutcome.SUCCEEDED),
		];
		const marks = chartMarks(runs, NOW, 24 * HOUR, 160);
		expect(marks.map((m) => m.id)).toEqual(["old", "new"]);
		expect(marks[0]?.durationMs).toBe(60_000);
	});

	test("merges crowded runs per slice and keeps the worst kind", () => {
		const runs = Array.from({ length: 6 }, (_, i) =>
			run(`r${i.toString()}`, 1 + i * 0.01, 10, CronRunOutcome.SUCCEEDED),
		);
		runs.push(run("bad", 1.02, 40, CronRunOutcome.FAILED));
		const marks = chartMarks(runs, NOW, 24 * HOUR, 4);
		expect(marks).toHaveLength(1);
		expect(marks[0]?.id).toBe("bad");
		expect(marks[0]?.kind).toBe("fail");
		expect(marks[0]?.durationMs).toBe(40_000);
		expect(marks[0]?.ids).toHaveLength(7);
	});
});

describe("runStats", () => {
	test("counts finished runs only", () => {
		const runs = [
			run("a", 1, 10, CronRunOutcome.SUCCEEDED),
			run("b", 2, 30, CronRunOutcome.SUCCEEDED),
			run("c", 3, 50, CronRunOutcome.FAILED),
			run("d", 4, 0, CronRunOutcome.MISSED),
			run("e", 0.1, 0, CronRunOutcome.RUNNING),
		];
		const stats = runStats(runs, NOW, 24 * HOUR);
		expect(stats.successRate).toBeCloseTo(66.67, 1);
		expect(stats.medianMs).toBe(30_000);
		expect(stats.longestMs).toBe(50_000);
		expect(stats.longestAtMs).toBe(NOW - 3 * HOUR);
	});

	test("has nothing to say without finished runs", () => {
		expect(runStats([], NOW, 24 * HOUR).successRate).toBeUndefined();
	});
});

describe("durationAxis", () => {
	test("rounds the top up to a whole step", () => {
		expect(durationAxis(47_000)).toEqual({ ticks: [0, 15_000, 30_000, 45_000, 60_000], maxMs: 60_000 });
		expect(durationAxis(0).maxMs).toBe(5000);
	});
});

describe("defaultRange", () => {
	test("picks the range from the gap between runs", () => {
		expect(defaultRange(15 * 60_000)).toBe("24h");
		expect(defaultRange(6 * HOUR)).toBe("7d");
		expect(defaultRange(24 * HOUR)).toBe("30d");
		expect(defaultRange(undefined)).toBe("30d");
	});
});
