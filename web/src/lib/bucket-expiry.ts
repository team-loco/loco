import { create } from "@bufbuild/protobuf";
import { BucketExpiryRuleSchema, type BucketExpiryRule } from "@gen/loco/deployment/v1/bucket_pb";

import { pluralize } from "@/lib/format";

/** An expiry rule as typed: the folder as the user wrote it and the days as text. */
export interface RuleDraft {
	prefix: string;
	days: string;
}

export const NEW_RULE_DAYS = "30";
export const MAX_RULE_DAYS = 9999;

/** A folder as the API stores it: no leading "/", ending in "/", empty for every object. */
export function normalizePrefix(prefix: string): string {
	const trimmed = prefix.trim().replace(/^\/+/, "");
	return trimmed === "" || trimmed.endsWith("/") ? trimmed : `${trimmed}/`;
}

export function rulesFromSpec(rules: readonly BucketExpiryRule[]): RuleDraft[] {
	return rules.map((rule) => ({
		prefix: rule.prefix,
		days: String(rule.days),
	}));
}

export function newRule(): RuleDraft {
	return { prefix: "", days: NEW_RULE_DAYS };
}

function daysOf(rule: RuleDraft): number {
	return /^\d+$/.test(rule.days) ? Number(rule.days) : 0;
}

export interface RuleProblems {
	days: boolean;
	folder: boolean;
	duplicate: boolean;
}

/** What is wrong with each rule: days not in 1..9999, a folder with an empty segment, or a folder another rule covers too. */
export function ruleProblems(rules: readonly RuleDraft[]): RuleProblems[] {
	const prefixes = rules.map((rule) => normalizePrefix(rule.prefix));
	return rules.map((rule, index) => {
		const days = daysOf(rule);
		const prefix = prefixes[index] ?? "";
		return {
			days: days < 1 || days > MAX_RULE_DAYS,
			folder: prefix !== "" && !/^([^/]+\/)+$/.test(prefix),
			duplicate: prefixes.indexOf(prefix) !== index,
		};
	});
}

export function rulesValid(rules: readonly RuleDraft[]): boolean {
	return ruleProblems(rules).every((p) => !p.days && !p.folder && !p.duplicate);
}

/** The rules to send. Call only when `rulesValid`. */
export function rulesToSpec(rules: readonly RuleDraft[]): BucketExpiryRule[] {
	return rules.map((rule) =>
		create(BucketExpiryRuleSchema, {
			prefix: normalizePrefix(rule.prefix),
			days: daysOf(rule),
		}),
	);
}

export function sameRules(a: readonly RuleDraft[], b: readonly RuleDraft[]): boolean {
	return (
		a.length === b.length &&
		a.every(
			(rule, i) =>
				normalizePrefix(rule.prefix) === normalizePrefix(b[i]?.prefix ?? "") && daysOf(rule) === daysOf(b[i] ?? rule),
		)
	);
}

/** The fewest days after which the rules delete the objects under `folder`, from the rules for that folder or a folder that holds it; undefined when no rule covers it. */
function expiryAge(rules: readonly BucketExpiryRule[], folder: string): number | undefined {
	const days = rules.filter((rule) => folder.startsWith(rule.prefix)).map((rule) => rule.days);
	return days.length === 0 ? undefined : Math.min(...days);
}

/** What the new rules delete that the live rules do not yet: a rule for a folder no live rule covers, or with fewer days than every live rule that covers its folder. Each is worded as the CLI's plan words it; a rule for every object names the folders whose own rule is already as short. Call only when `rulesValid`. */
export function deletesSooner(live: readonly BucketExpiryRule[], rules: readonly RuleDraft[]): string[] {
	return rulesToSpec(rules).flatMap((rule) => {
		const before = expiryAge(live, rule.prefix);
		if (before !== undefined && before <= rule.days) return [];
		const age = pluralize(rule.days, "day");
		if (rule.prefix !== "") return [`Deletes the objects under ${rule.prefix} older than ${age}.`];
		const covered = live.filter((liveRule) => liveRule.prefix !== "" && liveRule.days <= rule.days);
		if (covered.length === 0) return [`Deletes every object older than ${age}.`];
		const folders = covered.map((liveRule) => liveRule.prefix).join(", ");
		return [`Deletes every object older than ${age}, except under ${folders}, which already expire as soon.`];
	});
}

/** The facts-strip text: "Off", or each rule as "tmp/ after 7 days". */
export function describeRules(rules: readonly BucketExpiryRule[]): string {
	if (rules.length === 0) return "Off";
	return rules
		.map((rule) => `${rule.prefix === "" ? "Everything" : rule.prefix} after ${pluralize(rule.days, "day")}`)
		.join(", ");
}
