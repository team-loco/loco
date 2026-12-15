import { describe, expect, test } from "bun:test";

import { jobSettingsErrors, mergeVars, regionSizes, runsInSeveralRegions, type JobSettings } from "./job-form";

const limits = { maxRetries: 5, maxTimeoutSeconds: 86_400 };

const valid: JobSettings = {
	schedule: "0 3 * * *",
	timeZone: "UTC",
	regions: ["us-west"],
	cpu: "250m",
	memory: "256Mi",
	command: [],
	args: [],
	retries: "2",
	timeoutSeconds: "3600",
};

describe("jobSettingsErrors", () => {
	test("accepts scheduled and manual forms", () => {
		expect(jobSettingsErrors(valid, limits)).toEqual({});
		expect(jobSettingsErrors({ ...valid, command: ["/run", ""] }, limits)).toEqual({
			command: "A command entry can't be empty",
		});
		expect(jobSettingsErrors({ ...valid, args: [""] }, limits)).toEqual({});
		expect(jobSettingsErrors({ ...valid, schedule: "" }, limits)).toEqual({});
	});

	test("names each field that is wrong", () => {
		const errors = jobSettingsErrors(
			{ ...valid, schedule: "0 3 * *", regions: [], retries: "9", timeoutSeconds: "0" },
			limits,
		);
		expect(Object.keys(errors).toSorted()).toEqual(["regions", "retries", "schedule", "timeoutSeconds"]);
	});

	test("uses the installation's limits", () => {
		const tight = { maxRetries: 1, maxTimeoutSeconds: 60 };
		expect(Object.keys(jobSettingsErrors(valid, tight)).toSorted()).toEqual(["retries", "timeoutSeconds"]);
	});

	test("refuses text that is not a whole number", () => {
		expect(jobSettingsErrors({ ...valid, retries: "1.5" }, limits).retries).toBeDefined();
		expect(jobSettingsErrors({ ...valid, timeoutSeconds: "" }, limits).timeoutSeconds).toBeDefined();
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

	test("removes, edits and adds names that Object.prototype also has", () => {
		const names = ["toString", "constructor", "hasOwnProperty", "__proto__"];
		const fresh = Object.fromEntries(names.map((n) => [n, "old"]));
		expect(
			mergeVars(
				fresh,
				names.map((n) => row(n, "old")),
				[],
			),
		).toEqual({});
		expect(
			mergeVars(
				{},
				[],
				names.map((n) => row(n, "new")),
			),
		).toEqual(Object.fromEntries(names.map((n) => [n, "new"])));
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
