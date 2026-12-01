import { CronRunOutcome, type CronRun } from "@gen/loco/deployment/v1/cron_pb";
import { describe, expect, test } from "bun:test";

import { failedSentence } from "./CronIncident";

const run = (patch: Partial<CronRun>) => ({ outcome: CronRunOutcome.FAILED, attemptCount: 1, ...patch }) as CronRun;

describe("failedSentence", () => {
	test("names the exit code", () => {
		expect(failedSentence(run({ exitCode: 1 }), 0)).toBe("Last run failed with exit code 1");
	});

	test("names the attempts only after a retry", () => {
		expect(failedSentence(run({ exitCode: 2, attemptCount: 3 }), 0)).toBe(
			"Last run failed with exit code 2 after 3 attempts",
		);
	});

	test("leaves out an exit code the run lacks", () => {
		expect(failedSentence(run({}), 0)).toBe("Last run failed");
	});
});
