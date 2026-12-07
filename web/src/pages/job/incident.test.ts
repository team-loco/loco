import { JobRunOutcome, type JobRun } from "@gen/loco/deployment/v1/job_pb";
import { describe, expect, test } from "bun:test";

import { failedSentence } from "./JobIncident";

const UTC = { zone: "utc", clock: "24" } as const;

const run = (patch: Partial<JobRun>) => ({ outcome: JobRunOutcome.FAILED, attemptCount: 1, ...patch }) as JobRun;

describe("failedSentence", () => {
	test("names the exit code", () => {
		expect(failedSentence(run({ exitCode: 1 }), 0, UTC)).toBe("Last run failed with exit code 1");
	});

	test("names the attempts only after a retry", () => {
		expect(failedSentence(run({ exitCode: 2, attemptCount: 3 }), 0, UTC)).toBe(
			"Last run failed with exit code 2 after 3 attempts",
		);
	});

	test("leaves out an exit code the run lacks", () => {
		expect(failedSentence(run({}), 0, UTC)).toBe("Last run failed");
	});
});
