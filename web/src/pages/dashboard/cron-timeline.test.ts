import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import {
	CronRunBucketSchema,
	CronRunCountsSchema,
	CronRunOutcome,
	CronRunSchema,
	type CronRunBucket,
} from "@gen/loco/deployment/v1/cron_pb";

import { timelineTicks } from "./cron-timeline";

const NOW = Date.UTC(2026, 0, 15, 12, 30);
const HOUR = 3_600_000;
const clock = (ms: number) => new Date(ms).toISOString().slice(11, 16);

function bucket(index: number, outcome: CronRunOutcome, runs = 1): CronRunBucket {
	return create(CronRunBucketSchema, {
		index,
		counts: create(CronRunCountsSchema, {
			failed: outcome === CronRunOutcome.FAILED ? runs : 0,
			succeeded: outcome === CronRunOutcome.SUCCEEDED ? runs : 0,
		}),
		worstRun: create(CronRunSchema, { id: `run-${index.toString()}`, outcome, startedAt: timestampFromMs(NOW) }),
	});
}

describe("timelineTicks", () => {
	test("puts a bucket behind now and a scheduled time ahead of it", () => {
		const ticks = timelineTicks([bucket(100, CronRunOutcome.FAILED)], 200, [NOW + 6 * HOUR], NOW, clock);
		expect(ticks).toHaveLength(2);
		expect(ticks[0]).toMatchObject({ key: "run-100", kind: "fail", thin: false });
		expect(ticks[0]?.left).toBeCloseTo(25.125, 2);
		expect(ticks[1]).toEqual({
			key: `f${(NOW + 6 * HOUR).toString()}`,
			left: 62.5,
			thin: false,
			kind: "future",
			tip: "Scheduled, 18:30",
		});
	});

	test("names a single run by when it began, not by its bucket's middle", () => {
		const [tick] = timelineTicks([bucket(100, CronRunOutcome.FAILED)], 200, [], NOW, clock);
		expect(tick?.tip).toBe("Failed, 12:30");
	});

	test("counts the runs a bucket stands for", () => {
		const [tick] = timelineTicks([bucket(10, CronRunOutcome.FAILED, 3)], 200, [], NOW, clock);
		expect(tick?.tip).toContain("3 runs around");
		expect(tick?.tip).toContain("3 failed");
	});

	test("drops scheduled times beyond the 24 hours", () => {
		expect(timelineTicks([], 200, [NOW + 30 * HOUR], NOW, clock)).toEqual([]);
	});

	test("groups a busy schedule by hour through the final partial hour", () => {
		const times = Array.from({ length: 288 }, (_, i) => NOW + (i + 1) * 5 * 60_000);
		const ticks = timelineTicks([], 200, times, NOW, clock);
		expect(ticks.every((t) => t.kind === "future" && t.width !== undefined)).toBe(true);
		expect(ticks).toHaveLength(25);
		const last = ticks.at(-1);
		expect(last?.tip).toBe("Scheduled 12:00, 12:05, 12:10, 12:15, 12:20, 12:25, 12:30");
		expect((last?.left ?? 0) + (last?.width ?? 0)).toBeCloseTo(100, 5);
	});
});
