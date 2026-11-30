import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import { CronRunOutcome, CronRunSchema } from "@gen/loco/deployment/v1/cron_pb";

import { durationLabel, filterOutcomes, relativeLabel, runDurationMs } from "./runs";

describe("filterOutcomes", () => {
	test("groups the failing outcomes and lists every run for All", () => {
		expect(filterOutcomes("failed")).toEqual([CronRunOutcome.FAILED, CronRunOutcome.TIMED_OUT]);
		expect(filterOutcomes("queued")).toEqual([CronRunOutcome.PENDING]);
		expect(filterOutcomes("all")).toEqual([]);
		expect(filterOutcomes("unknown")).toEqual([]);
	});
});

describe("runDurationMs", () => {
	test("measures a finished run and a running one", () => {
		const finished = create(CronRunSchema, { startedAt: timestampFromMs(1_000), finishedAt: timestampFromMs(66_000) });
		expect(runDurationMs(finished, 999_999)).toBe(65_000);
		const running = create(CronRunSchema, { startedAt: timestampFromMs(1_000) });
		expect(runDurationMs(running, 11_000)).toBe(10_000);
	});

	test("has no duration before the start", () => {
		expect(runDurationMs(create(CronRunSchema), 5_000)).toBeUndefined();
	});
});

describe("durationLabel", () => {
	test("reads seconds, minutes and hours", () => {
		expect(durationLabel(42_000)).toBe("42s");
		expect(durationLabel(185_000)).toBe("3m 05s");
		expect(durationLabel(3_720_000)).toBe("1h 02m");
	});
});

describe("relativeLabel", () => {
	test("looks ahead and behind", () => {
		expect(relativeLabel(10 * 60_000, 0)).toBe("in 10m");
		expect(relativeLabel(0, 10 * 60_000)).toBe("10m ago");
		expect(relativeLabel(30_000, 0)).toBe("in under a minute");
	});
});
