import { describe, expect, test } from "bun:test";

import { matchingGroups, shouldSuggest, valueQuery } from "./reference-suggest";

const groups = [
	{ title: "Secrets in production", items: [{ name: "STRIPE_KEY", key: "STRIPE_KEY" }] },
	{
		title: "db",
		items: [
			{ name: "db.PRIVATE_URL", key: "DB_URL" },
			{ name: "db.PORT", key: "DB_PORT" },
		],
	},
];

describe("matchingGroups", () => {
	test("matches a resource output by its reference name, ignoring case and punctuation", () => {
		expect(matchingGroups(groups, "db.priv")).toEqual([
			{ title: "db", items: [{ name: "db.PRIVATE_URL", key: "DB_URL" }] },
		]);
	});

	test("matches by the variable key a pick would add", () => {
		expect(matchingGroups(groups, "DB_URL").flatMap((g) => g.items.map((i) => i.key))).toEqual(["DB_URL"]);
	});

	test("drops groups with no match", () => {
		expect(matchingGroups(groups, "stripe").map((g) => g.title)).toEqual(["Secrets in production"]);
		expect(matchingGroups(groups, "redis")).toEqual([]);
	});
});

describe("valueQuery", () => {
	test("reads the word before the cursor", () => {
		expect(valueQuery("a=1 db", 6)).toEqual({ start: 4, query: "db", explicit: false });
	});

	test("reads a URL as one word", () => {
		expect(valueQuery("postgres://app@db", 17)).toEqual({ start: 0, query: "postgres://app@db", explicit: false });
	});

	test("reads a started reference as explicit and strips its braces", () => {
		expect(valueQuery("x ${{ db", 8)).toEqual({ start: 2, query: "db", explicit: true });
		expect(valueQuery("$", 1)).toEqual({ start: 0, query: "", explicit: true });
	});

	test("ignores text after the cursor", () => {
		expect(valueQuery("db rest", 2)).toEqual({ start: 0, query: "db", explicit: false });
	});
});

describe("shouldSuggest", () => {
	test("opens for a started reference even without a match", () => {
		expect(shouldSuggest({ start: 0, query: "zz", explicit: true }, groups, 2)).toBe(true);
	});

	test("opens for a word with enough letters or digits that matches", () => {
		expect(shouldSuggest({ start: 0, query: "db", explicit: false }, groups, 2)).toBe(true);
		expect(shouldSuggest({ start: 0, query: "d", explicit: false }, groups, 2)).toBe(false);
		expect(shouldSuggest({ start: 0, query: "redis", explicit: false }, groups, 2)).toBe(false);
	});

	test("does not count punctuation toward the minimum", () => {
		expect(shouldSuggest({ start: 0, query: "--", explicit: false }, groups, 2)).toBe(false);
		expect(shouldSuggest({ start: 0, query: "d.", explicit: false }, groups, 2)).toBe(false);
	});
});
