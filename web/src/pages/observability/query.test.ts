import { describe, expect, test } from "bun:test";
import { Code, ConnectError } from "@connectrpc/connect";
import { createLoader, createSerializer } from "nuqs";
import { create, toBinary } from "@bufbuild/protobuf";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { LogEntrySchema } from "@gen/loco/observability/v1/observability_pb";

import {
	addRecent,
	carriedQuery,
	choiceTerm,
	chosenValues,
	buildBackendQuery,
	hasBoolean,
	parseQuery,
	queryKeyKind,
	queryError,
	queryKeyReason,
	messagePaths,
	insideOpenQuote,
	queryLevel,
	withToken,
	queryStr,
	searchWords,
	fieldValue,
	quoteValue,
	QUERY_PARSERS,
	queryValues,
	recentKey,
	recentQuery,
	shownRecent,
	tokenSupport,
	toQuery,
	unquoteValue,
	viewFields,
	type RecentQuery,
	type Token,
	readChoices,
	withAnotherChoice,
	withChoice,
	withResources,
} from "./query";
import type { QueryKeyKind } from "./query";
import { columnValue } from "./columns";
import { toRows } from "./rows";

const loadQuery = createLoader(QUERY_PARSERS);
const readQuery = (search: string) => toQuery(loadQuery(search));

describe("regional telemetry filters", () => {
	test("attributes each row to the recorded region and preserves unknown resources", () => {
		const entries = ["us-va-1", "us-ca-1", ""].map((region) =>
			create(LogEntrySchema, {
				resourceId: "removed-resource",
				body: "historical record",
				resourceAttributes: region === "" ? {} : { "loco.region": region },
			}),
		);
		const rows = toRows(entries, new Map());
		expect(rows.map((row) => row.region)).toEqual(["us-va-1", "us-ca-1", ""]);
		expect(rows.map((row) => row.resourceName)).toEqual(["resource", "resource", "resource"]);
		expect(new Set(rows.map((row) => row.key)).size).toBe(3);
	});
});

describe("level chips", () => {
	test("colour every error spelling the API accepts as error", () => {
		for (const value of ["error", "err", "fatal", "critical", "panic", "emergency", "alert"]) {
			expect(queryLevel(value)).toBe("error");
		}
	});
});

describe("omnibar tokens per view", () => {
	test("marks keys a view can't filter on and keeps the ones it can", () => {
		const { tokens } = parseQuery("resource:web -replica:web-1 @user.id:42");
		expect(tokenSupport("logs", tokens).map((s) => s.ok)).toEqual([true, true, true]);
		expect(tokenSupport("metrics", tokens).map((s) => s.ok)).toEqual([true, true, false]);
		expect(tokenSupport("traces", tokens).map((s) => s.ok)).toEqual([true, true, false]);
		expect(tokenSupport("events", tokens).map((s) => s.ok)).toEqual([true, false, false]);
	});

	test("reads resource links and replica shortcuts from the URL", () => {
		expect(readQuery("?r=web&q=timeout")).toEqual({
			tokens: [{ neg: false, key: "resource", value: "web" }],
			text: "timeout",
		});
		expect(readQuery("?r=web,api&q=timeout")).toEqual({
			tokens: [],
			text: "(resource:web OR resource:api) timeout",
		});
		expect(toQuery(loadQuery("?r=web,api"), "events").tokens.map((t) => t.value)).toEqual(["web", "api"]);
		expect(readQuery("?q=pod:web-7c41e9-x2kd9").tokens).toEqual([
			{ neg: false, key: "replica", value: "web-7c41e9-x2kd9" },
		]);
	});

	test("writes the query into q and drops the resource link", () => {
		const written = createSerializer(QUERY_PARSERS)(
			"?r=web&view=logs",
			queryValues([{ neg: true, key: "level", value: "debug" }], "slow"),
		);
		const params = new URLSearchParams(written);
		expect(params.get("r")).toBeNull();
		expect(params.get("q")).toBe("-level:debug slow");
		expect(params.get("view")).toBe("logs");
	});
});

describe("build log filters", () => {
	test("reads the build deep link and the build token", () => {
		const token: Token = { neg: false, key: "build", value: "b-123" };
		expect(readQuery("?q=build:b-123").tokens).toEqual([token]);
		expect(parseQuery("build:b-123 failed")).toEqual({ tokens: [token], text: "failed" });
	});
});

describe("recent queries", () => {
	test("keeps one list per organization, workspace and view", () => {
		const keys = [
			recentKey("o1", "w1", "logs"),
			recentKey("o1", "w1", "metrics"),
			recentKey("o1", "w1", "traces"),
			recentKey("o1", "w2", "logs"),
			recentKey("o2", "w1", "logs"),
		];
		expect(new Set(keys).size).toBe(keys.length);
		expect(recentKey("o1", "w1", "logs")).toBe(recentKey("o1", "w1", "logs"));
		expect(recentKey("o1", "w1", "events")).toBeNull();
	});

	test("puts the newest first and moves a repeated query to the top", () => {
		let list: RecentQuery[] = [];
		list = addRecent(list, "a", 1);
		list = addRecent(list, "b", 2);
		list = addRecent(list, "a", 3);
		expect(list).toEqual([
			{ q: "a", ts: 3 },
			{ q: "b", ts: 2 },
		]);
	});

	test("keeps eight and shows five, leaving out the current and pinned queries", () => {
		let list: RecentQuery[] = [];
		for (let i = 0; i < 10; i++) list = addRecent(list, `q${String(i)}`, i);
		expect(list.map((r) => r.q)).toEqual(["q9", "q8", "q7", "q6", "q5", "q4", "q3", "q2"]);
		expect(shownRecent(list, "q8", []).map((r) => r.q)).toEqual(["q9", "q7", "q6", "q5", "q4"]);
		expect(shownRecent(list, "q8", ["q9", "q6"]).map((r) => r.q)).toEqual(["q7", "q5", "q4", "q3", "q2"]);
	});

	test("saves only the parts of a query that apply to the view", () => {
		const { tokens, text } = parseQuery("resource:api @user.id:42 timeout");
		expect(recentQuery("logs", tokens, text)).toBe("resource:api @user.id:42 timeout");
		expect(recentQuery("metrics", tokens, text)).toBe("resource:api timeout");
		expect(recentQuery("traces", [], "")).toBe("");
	});
});

describe("log queries", () => {
	test("makes any field a chip and sends the bar's text as the query", () => {
		const { tokens, text } = parseQuery(
			'region:US-* -level:debug http.status_code:>=500 @roles[0]:admin path:"/a:b" timeout',
		);
		expect(tokens.map((t) => `${t.neg ? "-" : ""}${t.key}=${t.value}`)).toEqual([
			"region=US-*",
			"-level=debug",
			"http.status_code=>=500",
			"@roles[0]=admin",
			'path="/a:b"',
		]);
		expect(buildBackendQuery(tokens, text, null)).toEqual({
			query: 'region:US-* -level:debug http.status_code:>=500 @roles[0]:admin path:"/a:b" timeout',
			resourceIds: [],
			allEnvironments: false,
			impossible: false,
		});
	});

	test("keeps a query with AND, OR or parentheses whole, and groups it when a chip joins", () => {
		const q = '(level:error OR status:>=500) -path:/healthz "x OR y"';
		expect(parseQuery(q)).toEqual({ tokens: [], text: q });
		expect(parseQuery('a:b "x OR (y)"').tokens).toHaveLength(1);
		const token: Token = { neg: false, key: "trace", value: "abc" };
		expect(queryStr([token], "level:error OR level:warn")).toBe("trace:abc (level:error OR level:warn)");
		expect(queryStr([token], "(level:error OR level:warn) timeout")).toBe(
			"trace:abc (level:error OR level:warn) timeout",
		);
		expect(queryStr([token], "timeout")).toBe("trace:abc timeout");
	});

	test("a number field keeps comparisons bare and every other value exact", () => {
		for (const value of [">100", ">=0.5", "<3", "<=-2", "100..500", "1.5..2.5"]) {
			expect(fieldValue("duration", value)).toBe(value);
			expect(fieldValue("resource", value)).toBe(quoteValue(value));
		}
		expect(fieldValue("duration", ">abc")).toBe('">abc"');
		expect(fieldValue("duration", "1..x")).toBe('"1..x"');
		expect(fieldValue("resource", "web")).toBe("web");
		const token: Token = { neg: false, key: "duration", value: fieldValue("duration", ">100") };
		const written = createSerializer(QUERY_PARSERS)("", queryValues([token], ""));
		expect(readQuery(written)).toEqual({ tokens: [token], text: "" });
		expect(queryStr([token], "")).toBe("duration:>100");
	});

	test("quotes values that would read as syntax, and round trips them through the URL", () => {
		expect(quoteValue("GET")).toBe("GET");
		for (const value of ['curl 8 "x"', "/a:b", "/api/*", ">5", "1..2", "(x)", ""]) {
			expect(unquoteValue(quoteValue(value))).toBe(value);
			expect(quoteValue(value).startsWith('"')).toBe(true);
		}
		const token: Token = { neg: true, key: "user_agent", value: quoteValue('curl 8 "x"') };
		const written = createSerializer(QUERY_PARSERS)("", queryValues([token], "slow"));
		expect(readQuery(written)).toEqual({ tokens: [token], text: "slow" });
	});

	test("adds a filter once and replaces its opposite", () => {
		const only: Token = { neg: false, key: "user.id", value: "42" };
		const hide: Token = { neg: true, key: "user.id", value: "42" };
		const other: Token = { neg: false, key: "status", value: "error" };
		expect(withToken([other], only)).toEqual([other, only]);
		expect(withToken([other, only], { ...only })).toEqual([other, only]);
		expect(withToken([only, other], hide)).toEqual([other, hide]);
	});

	test("reads key:value as a field and @path:value as a path in the JSON message", () => {
		const { tokens, text } = parseQuery("-@user.id:42 @items[1].sku:B-2 level:error 10:30 user@example.com");
		expect(tokens).toEqual([
			{ neg: true, key: "@user.id", value: "42" },
			{ neg: false, key: "@items[1].sku", value: "B-2" },
			{ neg: false, key: "level", value: "error" },
		]);
		expect(text).toBe("10:30 user@example.com");
		expect(parseQuery('"invalid level:error received" path:"/a b" x')).toEqual({
			tokens: [{ neg: false, key: "path", value: '"/a b"' }],
			text: '"invalid level:error received" x',
		});
		expect(insideOpenQuote('"invalid level:error ', 9)).toBe(true);
		expect(insideOpenQuote('"done" level:error ', 7)).toBe(false);
		expect(parseQuery("Error: connection refused failed:")).toEqual({
			tokens: [],
			text: "Error: connection refused failed:",
		});
		expect(queryStr(tokens, text)).toBe("-@user.id:42 @items[1].sku:B-2 level:error 10:30 user@example.com");
	});

	test("offers @paths only where lines have a JSON message", () => {
		const { tokens } = parseQuery("@user.id:42");
		expect(tokenSupport("logs", tokens)[0]?.ok).toBe(true);
		for (const view of ["traces", "metrics", "events"] as const) {
			expect(tokenSupport(view, tokens)[0]).toEqual({
				ok: false,
				reason: `@user.id reads a log line's JSON message; ${view} have no message`,
			});
		}
	});

	test("lists the @paths of a JSON message's values", () => {
		expect(
			messagePaths(
				'{"user":{"id":9007199254740993,"name":"Ada"},"roles":["admin"],"ok":true,"x":null,"amount":1.50,"a.b":1,"has space":2}',
			),
		).toEqual([
			["@user.id", "9007199254740993"],
			["@user.name", "Ada"],
			["@roles[0]", "admin"],
			["@ok", "true"],
			["@amount", "1.5"],
		]);
		expect(messagePaths("plain text")).toEqual([]);
		expect(messagePaths("{broken")).toEqual([]);
	});

	test("says why an attribute key can't be filtered", () => {
		expect(queryKeyReason("http.status_code", "logs")).toBeNull();
		expect(queryKeyReason("loco.build.id", "logs")).toContain("Loco sets");
		expect(queryKeyReason("loco.workspace.id", "logs")).toContain("Loco sets");
		expect(queryKeyReason("level", "logs")).toContain("built-in");
		expect(queryKeyReason("has space", "logs")).toContain("can't be written");
		expect(queryKeyReason("level", "traces")).toBeNull();
		expect(queryKeyReason("duration", "traces")).toContain("built-in");
		expect(queryKeyReason("loco.workspace.id", "traces")).toBe("Loco sets loco.workspace.id; filter with resource");
	});

	test("reads the API's parse error and its position", () => {
		const error = new ConnectError("quote values that contain : at position 7", Code.InvalidArgument);
		const violations = create(BadRequestSchema, {
			fieldViolations: [{ field: "query", description: "quote values that contain :" }],
		});
		const info = create(ErrorInfoSchema, { reason: "QUERY_SYNTAX", metadata: { position: "7" } });
		error.details.push(
			{ type: BadRequestSchema.typeName, value: toBinary(BadRequestSchema, violations) },
			{ type: ErrorInfoSchema.typeName, value: toBinary(ErrorInfoSchema, info) },
		);
		expect(queryError(error, "path:/a:b")).toEqual({
			query: "path:/a:b",
			message: "quote values that contain :",
			position: 7,
		});
		expect(queryError(new ConnectError("bad at position 3", Code.InvalidArgument), "x")).toBeNull();
		expect(queryError(new ConnectError("boom", Code.Internal), "x")).toBeNull();
	});

	test("reads build logs across environments", () => {
		expect(buildBackendQuery(parseQuery("build:b-123").tokens, "", null).allEnvironments).toBe(true);
		expect(buildBackendQuery(parseQuery("-build:b-123").tokens, "", null).allEnvironments).toBe(false);
		for (const [q, all] of [
			["build:b-123 (level:error OR level:warn)", true],
			["(build:b-1 OR build:b-2)", true],
			["build:b-123 OR level:error", false],
		] as const) {
			const { tokens, text } = parseQuery(q);
			expect({ q, all: buildBackendQuery(tokens, text, null).allEnvironments }).toEqual({ q, all });
		}
	});

	test("scopes to the readable resources and waits until one is known", () => {
		expect(buildBackendQuery([], "", ["r1"]).resourceIds).toEqual(["r1"]);
		expect(buildBackendQuery([], "", []).impossible).toBe(true);
	});
});

describe("carriedQuery", () => {
	const views = ["logs", "metrics", "traces"] as const;

	test("carries terms both views read alike as written, and drops the rest", () => {
		const q = 'resource:web region:eu-west-1 level:error method:GET timeout -resource:"api"';
		expect(carriedQuery("logs", "metrics", q)).toBe('resource:web region:eu-west-1 -resource:"api"');
		expect(carriedQuery("logs", "traces", q)).toBe('resource:web -resource:"api"');
		expect(carriedQuery("traces", "logs", "region:eu-west-1")).toBeNull();
		expect(carriedQuery("logs", "logs", q)).toBe(q);
	});

	test("carries a group of resources between every pair of views", () => {
		const q = "(resource:a OR resource:b)";
		for (const from of views) for (const to of views) expect(carriedQuery(from, to, q)).toBe(q);
	});

	test("carries an OR whole when both views read its every field alike, and drops it otherwise", () => {
		const both = "-(resource:a OR region:us-ca-1)";
		expect(carriedQuery("logs", "metrics", `${both} level:error`)).toBe(both);
		expect(carriedQuery("logs", "traces", both)).toBeNull();
		expect(carriedQuery("metrics", "logs", "resource:a OR replica:web-*")).toBe("resource:a OR replica:web-*");
		expect(carriedQuery("logs", "metrics", "resource:a OR level:error")).toBeNull();
		expect(carriedQuery("traces", "logs", "resource:a OR status:error")).toBeNull();
		expect(carriedQuery("logs", "metrics", "-(resource:a OR timeout) region:us-ca-1")).toBe("region:us-ca-1");
		expect(carriedQuery("logs", "metrics", 'level:error OR "resource:a down"')).toBeNull();
		expect(carriedQuery("logs", "traces", "resource:a AND (level:error OR level:warn)")).toBe("resource:a");
	});

	test("the installation's views share components, clusters and nodes, and traces have no region field", () => {
		const q = "component:loco-api cluster:c1 node:n1 region:us-ca-1 resource:web";
		expect(carriedQuery("logs", "metrics", q, true)).toBe("component:loco-api cluster:c1 node:n1 region:us-ca-1");
		expect(carriedQuery("metrics", "traces", q, true)).toBe("component:loco-api cluster:c1 node:n1");
	});

	test("writes a choice as repeated terms for events, and as a group from them", () => {
		expect(carriedQuery("metrics", "events", "(resource:a OR resource:b) region:us-ca-1")).toBe(
			"resource:a resource:b region:us-ca-1",
		);
		expect(carriedQuery("logs", "events", "resource:a OR level:error")).toBeNull();
		expect(carriedQuery("events", "logs", "resource:a severity:error resource:b region:us-ca-1")).toBe(
			"(resource:a OR resource:b) region:us-ca-1",
		);
	});
});

describe("choices", () => {
	const read = (q: string) => readChoices(q, ["resource", "region"]);

	test("reads back every query it writes", () => {
		for (const [resource, region, written] of [
			[[], [], ""],
			[["a"], [], "resource:a"],
			[["a", "b"], [], "(resource:a OR resource:b)"],
			[["a", "b"], ["us-ca-1"], "(resource:a OR resource:b) region:us-ca-1"],
			[["x y", "OR"], [], '(resource:"x y" OR resource:OR)'],
		] as const) {
			const q = [choiceTerm("resource", resource), choiceTerm("region", region)].filter(Boolean).join(" ");
			expect(q).toBe(written);
			expect(read(q)).toEqual({ resource: [...resource], region: [...region] });
		}
		expect(read("resource:a OR resource:b")).toEqual({ resource: ["a", "b"], region: [] });
	});

	test("reads nothing from a query that says more", () => {
		for (const q of [
			"-resource:a",
			"resource:a*",
			"resource:a resource:b",
			"resource:a OR level:error",
			"(resource:a OR -resource:b)",
			"(resource:a OR region:b)",
			"(resource:a level:error)",
			"-(resource:a OR resource:b)",
			"resource:a timeout",
			"(resource:a",
			'resource:a "',
		]) {
			expect({ q, read: read(q) }).toEqual({ q, read: null });
		}
	});

	test("changes one field's choice and keeps the rest of the query", () => {
		expect(withChoice("resource:web timeout", "level", ["error", "warn"])).toBe(
			"resource:web timeout (level:error OR level:warn)",
		);
		expect(chosenValues("resource:web (level:error OR level:warn)", "level")).toEqual(["error", "warn"]);
		expect(withChoice("(level:error OR level:warn) -level:debug", "level", ["warn"])).toBe("-level:debug level:warn");
		expect(withChoice("a OR b", "level", ["warn"])).toBe("(a OR b) level:warn");
		expect(withChoice("level:error", "level", [])).toBe("");
	});

	test("adds a value to a field's choice, and leaves a field without one alone", () => {
		expect(withAnotherChoice("cluster:c1 node:n1", "cluster", "c2")).toBe("node:n1 (cluster:c1 OR cluster:c2)");
		expect(withAnotherChoice("(cluster:c1 OR cluster:c2)", "cluster", "c2")).toBe("(cluster:c1 OR cluster:c2)");
		expect(withAnotherChoice("-cluster:c1", "cluster", "c2")).toBeNull();
		expect(withAnotherChoice("cluster:c1", "cluster", "c*")).toBeNull();
	});
});

describe("installation scope fields", () => {
	test("offers components and clusters instead of resources and builds", () => {
		const keys = (installation: boolean) => viewFields("logs", installation).map((f) => f.key);
		expect(keys(true)).toContain("component");
		expect(keys(true)).toContain("cluster");
		expect(keys(true)).not.toContain("resource");
		expect(keys(true)).not.toContain("build");
		expect(keys(false)).toContain("resource");
		expect(keys(false)).not.toContain("component");
	});

	test("names the component and cluster of a line", () => {
		const entry = create(LogEntrySchema, {
			resourceAttributes: { "service.name": "loco-api", "loco.cluster.id": "control-plane" },
		});
		const row = toRows([entry], new Map(), true)[0];
		if (row === undefined) throw new Error("no row");
		expect(row.resourceName).toBe("loco-api");
		expect(columnValue(row, "cluster")).toBe("control-plane");
	});
});

const readCases = async (path: string): Promise<unknown> => await Bun.file(new URL(path, import.meta.url)).json();

describe("cases shared with the API", () => {
	test("a query splits into the fields and words the API parses", async () => {
		const cases = (await readCases("../../../../internal/logquery/testdata/terms.json")) as {
			input: string;
			want: { fields: { neg: boolean; key: string; value: string }[]; words: { neg: boolean; text: string }[] };
		}[];
		expect(cases.length).toBeGreaterThan(0);
		for (const { input, want } of cases) {
			// A query with AND, OR or parentheses stays whole text, so only its words are compared.
			const fields = hasBoolean(input) ? want.fields : parseQuery(input).tokens;
			expect({ input, fields, words: searchWords(input) }).toEqual({
				input,
				fields: want.fields,
				words: want.words.filter((w) => !w.neg).map((w) => w.text),
			});
		}
	});

	test("a key is built in, reserved, unwritable or a plain attribute, as the API treats it", async () => {
		const cases = (await readCases("../../../../internal/clickhouse/testdata/query-keys.json")) as {
			input: { key: string; view: "logs" | "traces" };
			want: QueryKeyKind;
		}[];
		expect(cases.length).toBeGreaterThan(0);
		for (const { input, want } of cases) {
			expect({ ...input, kind: queryKeyKind(input.key, input.view) }).toEqual({ ...input, kind: want });
		}
	});
});

describe("narrowing a query to resources", () => {
	test("several resources match any of them, and a boolean query stays whole", () => {
		expect(withResources("level:error", ["api"])).toBe("resource:api level:error");
		expect(withResources("a OR b", ["api", "web"])).toBe("(resource:api OR resource:web) (a OR b)");
		expect(withResources("a OR b", [])).toBe("a OR b");
		expect(withResources(" ", ["api"])).toBe("resource:api");
	});
});
