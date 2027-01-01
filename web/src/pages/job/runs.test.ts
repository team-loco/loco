import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import {
	JobMissedReason,
	JobRunOutcome,
	JobRunAttemptSchema,
	JobRunSchema,
	JobRunTrigger,
} from "@gen/loco/deployment/v1/job_pb";

import {
	filterOutcomes,
	logWindow,
	runDurationMs,
	runLogQuery,
	triggerLabel,
	attemptDurationMs,
	attemptEndReason,
	attemptOutcome,
	runRegions,
} from "./runs";

describe("filterOutcomes", () => {
	test("groups the failing outcomes and lists every run for All", () => {
		expect(filterOutcomes("failed")).toEqual([JobRunOutcome.FAILED, JobRunOutcome.TIMED_OUT]);
		expect(filterOutcomes("queued")).toEqual([JobRunOutcome.PENDING]);
		expect(filterOutcomes("all")).toEqual([]);
		expect(filterOutcomes("unknown")).toEqual([]);
	});
});

describe("triggerLabel", () => {
	test("says why a missed run started none, naming the run still going", () => {
		const missed = { outcome: JobRunOutcome.MISSED, missedReason: JobMissedReason.STILL_RUNNING };
		expect(triggerLabel(create(JobRunSchema, missed))).toBe("The previous run was still going");
		const blocked = create(JobRunSchema, { ...missed, blockedByRunId: "019a6f3e-8c2b-7d41-9e5f-3b2a1c0d9e8f" });
		expect(triggerLabel(blocked)).toBe("Run 1c0d9e8f was still going");
		const down = create(JobRunSchema, { outcome: JobRunOutcome.MISSED, missedReason: JobMissedReason.CLUSTER_DOWN });
		expect(triggerLabel(down)).toBe("The cluster was down");
	});
});

describe("runDurationMs", () => {
	test("measures a finished run and a running one", () => {
		const finished = create(JobRunSchema, { startedAt: timestampFromMs(1_000), finishedAt: timestampFromMs(66_000) });
		expect(runDurationMs(finished, 999_999)).toBe(65_000);
		const running = create(JobRunSchema, { startedAt: timestampFromMs(1_000) });
		expect(runDurationMs(running, 11_000)).toBe(10_000);
	});

	test("has no duration before the start", () => {
		expect(runDurationMs(create(JobRunSchema), 5_000)).toBeUndefined();
	});
});

describe("runLogQuery", () => {
	test("selects the run by its ID", () => {
		expect(runLogQuery("0199b6c4-5d1e-7f00-8000-000000000a02")).toBe("run:0199b6c4-5d1e-7f00-8000-000000000a02");
	});
});

describe("logWindow", () => {
	test("covers a finished run from a minute before its start to a minute after its end", () => {
		expect(logWindow(10 * 60_000, 20 * 60_000, 99 * 60_000)).toEqual({ from: 9 * 60_000, to: 21 * 60_000 });
	});

	test("ends now for a run still going and starts a minute before now for one not started", () => {
		expect(logWindow(10 * 60_000, undefined, 15 * 60_000)).toEqual({ from: 9 * 60_000, to: 15 * 60_000 });
		expect(logWindow(undefined, undefined, 15 * 60_000)).toEqual({ from: 14 * 60_000, to: 15 * 60_000 });
	});
});

describe("triggerLabel", () => {
	test("names the person who triggered a manual run", () => {
		const run = create(JobRunSchema, {
			trigger: JobRunTrigger.MANUAL,
			outcome: JobRunOutcome.SUCCEEDED,
			requestedBy: { id: "u1", name: "dev", email: "" },
		});
		expect(triggerLabel(run)).toBe("Manually triggered by dev");
		expect(triggerLabel(create(JobRunSchema, { trigger: JobRunTrigger.SCHEDULE }))).toBe("Schedule");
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
			create(JobRunAttemptSchema, {
				...(finished ? { finishedAt: timestampFromMs(1) } : {}),
				...(exitCode === undefined ? {} : { exitCode }),
			});
		expect(attemptOutcome(attempt(false))).toBe(JobRunOutcome.RUNNING);
		expect(attemptOutcome(attempt(true, 0))).toBe(JobRunOutcome.SUCCEEDED);
		expect(attemptOutcome(attempt(true, 137))).toBe(JobRunOutcome.FAILED);
		expect(attemptOutcome(attempt(true))).toBe(JobRunOutcome.FAILED);
	});
});

describe("attemptEndReason", () => {
	test("puts the pod reasons that say more than an exit code in the console's words", () => {
		const reason = (r: string) => attemptEndReason(create(JobRunAttemptSchema, { reason: r }));
		expect(reason("OOMKilled")).toBe("Out of memory");
		expect(reason("OutOfcpu")).toBe("No room to run");
		expect(reason("OutOfephemeral-storage")).toBe("No room to run");
		expect(reason("Evicted")).toBe("Removed from its node");
		expect(reason("NodeShutdown")).toBe("Removed from its node");
		expect(reason("Error")).toBeUndefined();
		expect(reason("ContainerStatusUnknown")).toBeUndefined();
	});
});

describe("attemptDurationMs", () => {
	const at = (s: number) => timestampFromMs(s * 1000);
	test("uses the attempt's own times, else the run's for one attempt", () => {
		const own = create(JobRunAttemptSchema, { startedAt: at(10), finishedAt: at(50) });
		const flat = create(JobRunAttemptSchema, { startedAt: at(10), finishedAt: at(10) });
		const single = create(JobRunSchema, { startedAt: at(10), finishedAt: at(13), attempts: [flat] });
		const several = create(JobRunSchema, { startedAt: at(10), finishedAt: at(13), attempts: [flat, own] });
		expect(attemptDurationMs(own, several, 0)).toBe(40_000);
		expect(attemptDurationMs(flat, single, 0)).toBe(3000);
		expect(attemptDurationMs(flat, several, 0)).toBeUndefined();
	});
});
