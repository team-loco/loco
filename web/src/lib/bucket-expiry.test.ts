import { create } from "@bufbuild/protobuf";
import { BucketExpiryRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { expect, test } from "bun:test";

import { describeRules, newRule, normalizePrefix, ruleProblems, rulesToSpec, rulesValid } from "./bucket-expiry";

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
