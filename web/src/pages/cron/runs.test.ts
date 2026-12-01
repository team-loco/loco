import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import {
	CronMissedReason,
	CronRunOutcome,
	CronRunAttemptSchema,
	CronRunSchema,
	CronRunTrigger,
} from "@gen/loco/deployment/v1/cron_pb";

import {
	durationLabel,
	filterOutcomes,
	logWindow,
	relativeLabel,
	runDurationMs,
	runLogQuery,
	triggerLabel,
	attemptDurationMs,
	attemptOutcome,
	weekdayDateTimeIn,
	preciseRelativeLabel,
	runRegions,
} from "./runs";

describe("filterOutcomes", () => {
	test("groups the failing outcomes and lists every run for All", () => {
		expect(filterOutcomes("failed")).toEqual([CronRunOutcome.FAILED, CronRunOutcome.TIMED_OUT]);
		expect(filterOutcomes("queued")).toEqual([CronRunOutcome.PENDING]);
		expect(filterOutcomes("all")).toEqual([]);
		expect(filterOutcomes("unknown")).toEqual([]);
	});
});

describe("triggerLabel", () => {
	test("says why a missed run started none, naming the run still going", () => {
		const missed = { outcome: CronRunOutcome.MISSED, missedReason: CronMissedReason.STILL_RUNNING };
		expect(triggerLabel(create(CronRunSchema, missed))).toBe("The previous run was still going");
		const blocked = create(CronRunSchema, { ...missed, blockedByRunId: "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e8f" });
		expect(triggerLabel(blocked)).toBe("Run 1c0d9e8f was still going");
		const down = create(CronRunSchema, { outcome: CronRunOutcome.MISSED, missedReason: CronMissedReason.CLUSTER_DOWN });
		expect(triggerLabel(down)).toBe("The cluster was down");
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

describe("runLogQuery", () => {
	test("selects the run by its ID", () => {
		expect(runLogQuery("0199b6c4-5d1e-7f00-8000-000000000a02")).toBe("@run:0199b6c4-5d1e-7f00-8000-000000000a02");
	});
});

describe("logWindow", () => {
	test("covers a finished run from a minute before its start to two minutes after its end", () => {
		expect(logWindow(10 * 60_000, 20 * 60_000, 99 * 60_000)).toEqual({ from: 9 * 60_000, to: 22 * 60_000 });
	});

	test("ends now for a run still going and starts a minute before now for one not started", () => {
		expect(logWindow(10 * 60_000, undefined, 15 * 60_000)).toEqual({ from: 9 * 60_000, to: 15 * 60_000 });
		expect(logWindow(undefined, undefined, 15 * 60_000)).toEqual({ from: 14 * 60_000, to: 15 * 60_000 });
	});
});

describe("preciseRelativeLabel", () => {
	const now = 1_000_000_000;
	test("names the two largest units", () => {
		expect(preciseRelativeLabel(now + (4 * 60 + 4) * 60_000, now)).toBe("in 4h 4m");
		expect(preciseRelativeLabel(now + (28 * 60 + 5) * 60_000, now)).toBe("in 1d 4h");
		expect(preciseRelativeLabel(now - (19 * 60 + 55) * 60_000, now)).toBe("19h 55m ago");
		expect(preciseRelativeLabel(now + 12 * 60_000, now)).toBe("in 12m");
	});
});

describe("triggerLabel", () => {
	test("names the person who triggered a manual run", () => {
		const run = create(CronRunSchema, {
			trigger: CronRunTrigger.MANUAL,
			outcome: CronRunOutcome.SUCCEEDED,
			requestedBy: { id: "u1", name: "dev", email: "" },
		});
		expect(triggerLabel(run)).toBe("Manually triggered by dev");
		expect(triggerLabel(create(CronRunSchema, { trigger: CronRunTrigger.SCHEDULE }))).toBe("Schedule");
	});
});

describe("runRegions", () => {
	test("sends every region as no region", () => {
		expect(runRegions(["us-a", "us-b"], ["us-a", "us-b"])).toBeUndefined();
		expect(runRegions(["us-b"], ["us-a", "us-b"])).toEqual(["us-b"]);
	});
});

describe("attemptOutcome", () => {
	test("reads an attempt by whether it finished and its exit code", () => {
		const attempt = (finished: boolean, exitCode?: number) =>
			create(CronRunAttemptSchema, {
				...(finished ? { finishedAt: timestampFromMs(1) } : {}),
				...(exitCode === undefined ? {} : { exitCode }),
			});
		expect(attemptOutcome(attempt(false))).toBe(CronRunOutcome.RUNNING);
		expect(attemptOutcome(attempt(true, 0))).toBe(CronRunOutcome.SUCCEEDED);
		expect(attemptOutcome(attempt(true, 137))).toBe(CronRunOutcome.FAILED);
		expect(attemptOutcome(attempt(true))).toBe(CronRunOutcome.FAILED);
	});
});

describe("weekdayDateTimeIn", () => {
	const pref = { zone: "utc", clock: "24" } as const;
	test("reads the time in the job's zone", () => {
		const ms = Date.UTC(2026, 10, 11, 7, 0);
		expect(weekdayDateTimeIn(ms, "America/New_York", pref)).toBe("Wed Nov 11, 02:00");
		expect(weekdayDateTimeIn(ms, "", pref)).toBe("Wed Nov 11, 07:00");
	});
});

describe("attemptDurationMs", () => {
	const at = (s: number) => timestampFromMs(s * 1000);
	test("uses the attempt's own times, else the run's for one attempt", () => {
		const own = create(CronRunAttemptSchema, { startedAt: at(10), finishedAt: at(50) });
		const flat = create(CronRunAttemptSchema, { startedAt: at(10), finishedAt: at(10) });
		const single = create(CronRunSchema, { startedAt: at(10), finishedAt: at(13), attempts: [flat] });
		const several = create(CronRunSchema, { startedAt: at(10), finishedAt: at(13), attempts: [flat, own] });
		expect(attemptDurationMs(own, several, 0)).toBe(40_000);
		expect(attemptDurationMs(flat, single, 0)).toBe(3000);
		expect(attemptDurationMs(flat, several, 0)).toBeUndefined();
	});
});
