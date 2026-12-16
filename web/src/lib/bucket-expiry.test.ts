import { create } from "@bufbuild/protobuf";
import { BucketExpiryRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { expect, test } from "bun:test";

import {
	deletesSooner,
	describeRules,
	newRule,
	normalizePrefix,
	ruleProblems,
	rulesToSpec,
	rulesValid,
} from "./bucket-expiry";

test("a folder gets one trailing slash and no leading one", () => {
	expect(normalizePrefix("/tmp")).toBe("tmp/");
	expect(normalizePrefix("exports/2026/")).toBe("exports/2026/");
	expect(normalizePrefix("  ")).toBe("");
});

test("rules are checked for days, empty folder segments and a folder covered twice", () => {
	const problems = ruleProblems([
		{ prefix: "tmp", days: "7" },
		{ prefix: "tmp/", days: "0" },
		{ prefix: "a//b", days: "5" },
		{ prefix: "", days: "10000" },
	]);
	expect(problems.map((p) => [p.days, p.folder, p.duplicate])).toEqual([
		[false, false, false],
		[true, false, true],
		[false, true, false],
		[true, false, false],
	]);
	expect(rulesValid([{ prefix: "tmp", days: "7" }, newRule()])).toBe(true);
});

test("rules are sent with normalized folders and numeric days", () => {
	expect(rulesToSpec([{ prefix: "/tmp", days: "7" }]).map((r) => [r.prefix, r.days])).toEqual([["tmp/", 7]]);
});

test("the facts strip names every rule", () => {
	const rule = (prefix: string, days: number) => create(BucketExpiryRuleSchema, { prefix, days });
	expect(describeRules([])).toBe("Off");
	expect(describeRules([rule("tmp/", 7), rule("", 1)])).toBe("tmp/ after 7 days, Everything after 1 day");
});

const live = [
	create(BucketExpiryRuleSchema, { prefix: "tmp/", days: 7 }),
	create(BucketExpiryRuleSchema, { prefix: "logs/", days: 30 }),
];

test("a rule that deletes sooner than the live rules is named, one that keeps or lengthens is not", () => {
	expect(deletesSooner(live, [{ prefix: "tmp", days: "1" }])).toEqual([
		"Deletes the objects under tmp/ older than 1 day.",
	]);
	expect(
		deletesSooner(live, [
			{ prefix: "tmp", days: "7" },
			{ prefix: "logs", days: "90" },
		]),
	).toEqual([]);
	expect(deletesSooner(live, [])).toEqual([]);
});

test("a rule for a folder no live rule covers deletes what was never due, and a rule below a covered folder follows that folder", () => {
	expect(deletesSooner(live, [{ prefix: "exports/", days: "3" }])).toEqual([
		"Deletes the objects under exports/ older than 3 days.",
	]);
	expect(deletesSooner(live, [{ prefix: "tmp/cache", days: "7" }])).toEqual([]);
	expect(deletesSooner(live, [{ prefix: "tmp/cache", days: "2" }])).toEqual([
		"Deletes the objects under tmp/cache/ older than 2 days.",
	]);
	expect(deletesSooner([], [{ prefix: "", days: "5" }])).toEqual(["Deletes every object older than 5 days."]);
	expect(
		deletesSooner([create(BucketExpiryRuleSchema, { prefix: "", days: 5 })], [{ prefix: "a", days: "5" }]),
	).toEqual([]);
});

test("a rule for every object names the folders whose own rule already expires as soon", () => {
	const rules = [
		create(BucketExpiryRuleSchema, { prefix: "tmp/", days: 3 }),
		create(BucketExpiryRuleSchema, { prefix: "logs/", days: 30 }),
	];
	expect(deletesSooner(rules, [{ prefix: "", days: "10" }])).toEqual([
		"Deletes every object older than 10 days, except under tmp/, which already expire as soon.",
	]);
});
