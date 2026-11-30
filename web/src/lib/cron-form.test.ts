import { describe, expect, test } from "bun:test";

import { cronSettingsErrors, hasCronErrors, runsInSeveralRegions, type CronSettings } from "./cron-form";

const valid: CronSettings = {
	schedule: "0 3 * * *",
	timeZone: "UTC",
	regions: ["us-west"],
	cpu: "250m",
	memory: "256Mi",
	command: "",
	args: "",
	retries: "2",
	timeoutSeconds: "3600",
};

describe("cronSettingsErrors", () => {
	test("accepts a complete form", () => {
		expect(hasCronErrors(cronSettingsErrors(valid, ["UTC"]))).toBe(false);
	});

	test("names each field that is wrong", () => {
		const errors = cronSettingsErrors(
			{ ...valid, schedule: "", timeZone: "Mars/Base", regions: [], retries: "9", timeoutSeconds: "0" },
			["UTC"],
		);
		expect(Object.keys(errors).toSorted()).toEqual(["regions", "retries", "schedule", "timeZone", "timeoutSeconds"]);
	});

	test("refuses text that is not a whole number", () => {
		expect(cronSettingsErrors({ ...valid, retries: "1.5" }, ["UTC"]).retries).toBeDefined();
		expect(cronSettingsErrors({ ...valid, timeoutSeconds: "" }, ["UTC"]).timeoutSeconds).toBeDefined();
	});
});

test("a job in two regions runs more than once", () => {
	expect(runsInSeveralRegions(["a", "b"])).toBe(true);
	expect(runsInSeveralRegions(["a"])).toBe(false);
});
