import { describe, expect, test } from "bun:test";

import {
	cronDeploymentSpec,
	cronSettingsErrors,
	mergeVars,
	runsInSeveralRegions,
	type CronSettings,
} from "./cron-form";

const limits = { maxRetries: 5, maxTimeoutSeconds: 86_400 };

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
		const tight = { maxRetries: 1, maxTimeoutSeconds: 60 };
		expect(Object.keys(cronSettingsErrors(valid, tight)).toSorted()).toEqual(["retries", "timeoutSeconds"]);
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

describe("cronDeploymentSpec", () => {
	test("sizes each region by its own size, else the form's", () => {
		const spec = cronDeploymentSpec(valid, { type: "image", image: "img" }, {}, ["a", "b"], {
			a: { cpu: "1", memory: "1Gi" },
		});
		expect(spec.regions).toEqual({ a: { cpu: "1", memory: "1Gi" }, b: { cpu: "250m", memory: "256Mi" } });
		expect(spec.retries).toBe(2);
	});
});
