import { describe, expect, test } from "bun:test";

import {
	cronSavePlan,
	cronSettingsErrors,
	mergeVars,
	regionSizes,
	runsInSeveralRegions,
	type CronSettings,
} from "./cron-form";

const limits = { maxRetries: 5, maxTimeoutSeconds: 86_400, minIntervalSeconds: 300 };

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
		expect(cronSettingsErrors(valid, limits)).toEqual({});
	});

	test("names each field that is wrong", () => {
		const errors = cronSettingsErrors(
			{ ...valid, schedule: "", regions: [], retries: "9", timeoutSeconds: "0" },
			limits,
		);
		expect(Object.keys(errors).toSorted()).toEqual(["regions", "retries", "schedule", "timeoutSeconds"]);
	});

	test("uses the installation's limits", () => {
		const tight = { maxRetries: 1, maxTimeoutSeconds: 60, minIntervalSeconds: 300 };
		expect(Object.keys(cronSettingsErrors(valid, tight)).toSorted()).toEqual(["retries", "timeoutSeconds"]);
	});

	test("refuses a schedule under the installation's minimum interval", () => {
		expect(cronSettingsErrors({ ...valid, schedule: "*/2 * * * *" }, limits).schedule).toBe(
			"Scheduled times must be at least 5 minutes apart.",
		);
	});

	test("refuses text that is not a whole number", () => {
		expect(cronSettingsErrors({ ...valid, retries: "1.5" }, limits).retries).toBeDefined();
		expect(cronSettingsErrors({ ...valid, timeoutSeconds: "" }, limits).timeoutSeconds).toBeDefined();
	});
});

test("a job in two regions runs more than once", () => {
	expect(runsInSeveralRegions(["a", "b"])).toBe(true);
	expect(runsInSeveralRegions(["a"])).toBe(false);
});

describe("mergeVars", () => {
	const row = (key: string, value: string) => ({ id: key, key, value });

	test("keeps variables changed elsewhere and applies this edit", () => {
		const fresh = { A: "1", B: "2", C: "3" };
		const base = [row("A", "1"), row("B", "2")];
		const edited = [row("A", "9"), row("D", "4")];
		expect(mergeVars(fresh, base, edited)).toEqual({ A: "9", C: "3", D: "4" });
	});

	test("changes nothing when nothing was edited", () => {
		const base = [row("A", "1")];
		expect(mergeVars({ A: "7" }, base, base)).toEqual({ A: "7" });
	});
});

describe("regionSizes", () => {
	test("keeps each region's size unless one was chosen", () => {
		const existing = { a: { cpu: "1", memory: "1Gi" } };
		const form = { ...valid, regions: ["a", "b"] };
		expect(regionSizes(form, existing, false)).toEqual({
			a: { cpu: "1", memory: "1Gi" },
			b: { cpu: "250m", memory: "256Mi" },
		});
		expect(regionSizes(form, existing, true)["a"]).toEqual({ cpu: "250m", memory: "256Mi" });
	});
});

describe("cronSavePlan", () => {
	const none = { metadata: false, settings: false, container: false, regionsRemoved: false };

	test("a schedule or region change only updates the configuration", () => {
		expect(cronSavePlan({ ...none, settings: true })).toEqual({ deploy: false, update: true, configure: true });
	});

	test("an image change is one deploy", () => {
		expect(cronSavePlan({ ...none, container: true, settings: true })).toEqual({
			deploy: true,
			update: false,
			configure: false,
		});
	});

	test("removing a region after a deploy updates the configuration", () => {
		expect(cronSavePlan({ ...none, container: true, regionsRemoved: true })).toEqual({
			deploy: true,
			update: true,
			configure: true,
		});
	});

	test("a name change alone only updates", () => {
		expect(cronSavePlan({ ...none, metadata: true })).toEqual({ deploy: false, update: true, configure: false });
	});
});
