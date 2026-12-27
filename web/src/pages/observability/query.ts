import { Code, ConnectError } from "@connectrpc/connect";
import { createParser, parseAsArrayOf, parseAsString } from "nuqs";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { LogLevel } from "@gen/loco/observability/v1/observability_pb";

import type { ObservabilityView } from "@/lib/routes";

export type Level = "error" | "warn" | "info" | "debug";

export const LEVELS: Level[] = ["error", "warn", "info", "debug"];

const LOG_LEVELS: Record<LogLevel, Level> = {
	[LogLevel.UNSPECIFIED]: "info",
	[LogLevel.DEBUG]: "debug",
	[LogLevel.INFO]: "info",
	[LogLevel.WARN]: "warn",
	[LogLevel.ERROR]: "error",
};

export function logLevel(level: LogLevel): Level {
	return LOG_LEVELS[level];
}

/** The level a level query value names. */
export function queryLevel(value: string): Level {
	const s = value.toLowerCase();
	if (
		s.startsWith("err") ||
		s.startsWith("fatal") ||
		s.startsWith("crit") ||
		s.startsWith("emerg") ||
		s.startsWith("panic") ||
		s.startsWith("alert")
	) {
		return "error";
	}
	if (s.startsWith("warn")) return "warn";
	if (s.startsWith("debug") || s.startsWith("trace")) return "debug";
	return "info";
}

export type FieldKey =
	| "resource"
	| "deployment"
	| "component"
	| "cluster"
	| "level"
	| "replica"
	| "build"
	| "run"
	| "region"
	| "method"
	| "type"
	| "status"
	| "trace"
	| "duration"
	| "span"
	| "spans"
	| "severity"
	| "reason"
	| "producer";

export interface FieldDef {
	key: FieldKey;
	label: string;
	views: ObservabilityView[];
	negate: ObservabilityView[];
	/** Whether the field compares numbers, as in >100 or 100..500. */
	number?: boolean;
	/** Offered only in the workspace or the installation scope; unset means both. */
	scope?: "workspace" | "installation";
}

const ALL_VIEWS: ObservabilityView[] = ["logs", "metrics", "traces", "events"];
const SYSTEM_VIEWS: ObservabilityView[] = ["logs", "metrics", "traces"];
const REGION_VIEWS: ObservabilityView[] = ["logs", "metrics", "events"];

export const FIELDS: FieldDef[] = [
	{ key: "resource", label: "Resource", views: ALL_VIEWS, negate: ALL_VIEWS, scope: "workspace" },
	{ key: "deployment", label: "Deployment", views: ["events"], negate: [], scope: "workspace" },
	{ key: "component", label: "Component", views: SYSTEM_VIEWS, negate: ["logs", "traces"], scope: "installation" },
	{ key: "cluster", label: "Cluster", views: SYSTEM_VIEWS, negate: ["logs", "traces"], scope: "installation" },
	{ key: "level", label: "Level", views: ["logs"], negate: ["logs"] },
	{ key: "replica", label: "Replica", views: ["logs"], negate: ["logs"] },
	{ key: "build", label: "Build ID", views: ["logs"], negate: ["logs"], scope: "workspace" },
	{ key: "run", label: "Job run ID", views: ["logs"], negate: ["logs"], scope: "workspace" },
	{ key: "region", label: "Region", views: REGION_VIEWS, negate: REGION_VIEWS },
	{ key: "method", label: "HTTP method", views: ["logs"], negate: ["logs"] },
	{ key: "severity", label: "Severity", views: ["events"], negate: ["events"] },
	{ key: "reason", label: "Reason", views: ["events"], negate: ["events"] },
	{ key: "producer", label: "Reported by", views: ["events"], negate: ["events"] },
	{ key: "type", label: "Event type", views: ["events"], negate: ["events"] },
	{ key: "status", label: "Trace status", views: ["traces"], negate: ["traces"] },
	{ key: "trace", label: "Trace ID", views: ["logs", "traces"], negate: ["logs"] },
	{ key: "duration", label: "Duration (ms)", views: ["traces"], negate: [], number: true },
	{ key: "span", label: "Span name", views: ["traces"], negate: ["traces"] },
	{ key: "spans", label: "Span count", views: ["traces"], negate: [], number: true },
];

const KEY_ALIASES: Record<string, string> = { pod: "replica", trace_id: "trace" };

export function fieldDef(key: string): FieldDef | undefined {
	return FIELDS.find((f) => f.key === key);
}

export function viewFields(view: ObservabilityView, installation = false): FieldDef[] {
	const scope = installation ? "installation" : "workspace";
	return FIELDS.filter((f) => f.views.includes(view) && (f.scope === undefined || f.scope === scope));
}

export function searchesText(view: ObservabilityView): boolean {
	return view !== "metrics";
}

/** A key:value term, or an @path:value term whose key keeps its @; value is written as in the query, quotes included. */
export interface Token {
	neg: boolean;
	key: string;
	value: string;
}

// Cases: internal/logquery/testdata/terms.json.
const NAME = String.raw`[\p{L}\p{N}_\-/]+(?:\[\d+\])*`;
const BARE_KEY = String.raw`[\p{L}_][\p{L}\p{N}_.\-/]*`;
const KEY = String.raw`(?:${BARE_KEY}|@${NAME}(?:\.${NAME})*)`;
const VALUE = String.raw`(?:"(?:[^"\\]|\\.)*"|[^\s"()]+)`;
const TOKEN_RE = new RegExp(String.raw`(?<=^|\s)(-?)(${KEY}):(${VALUE})(?=\s|$)`, "gu");
export const COMPLETED_TOKEN_RE = new RegExp(String.raw`(^|\s)(-?)(${KEY}):(${VALUE})\s$`, "u");
const QUERY_KEY_RE = new RegExp(String.raw`^${BARE_KEY}$`, "u");
const QUOTED_RE = /"(?:[^"\\]|\\.)*"/g;
const BOOLEAN_RE = /(^|\s)(AND|OR)(?=\s|$)|[()]/;
const BARE_VALUE_RE = /^[^\s"():*<>]+$/;
const FIELD_RE = new RegExp(String.raw`(?<=^|[\s(])-?(${KEY}):${VALUE}`, "gu");
const WORD_RE = /(-?)("(?:[^"\\]|\\.)*"|[^\s"()]+)/g;

export const BUILD_ID_LABEL = "loco.build.id";

/** Whether text combines terms with AND, OR or parentheses, outside quoted phrases. */
export function hasBoolean(text: string): boolean {
	return BOOLEAN_RE.test(text.replace(QUOTED_RE, '""'));
}

// Cases: internal/clickhouse/testdata/query-keys.json.
const BUILTIN_KEYS = {
	logs: new Set(["level", "trace", "resource", "replica", "build", "run", "region"]),
	traces: new Set(["status", "duration", "trace", "resource", "span", "spans"]),
};
const RESERVED_HINT = { logs: "resource, region or build", traces: "resource" };

export type QueryKeyKind = "attribute" | "builtin" | "reserved" | "invalid";

/** How a query treats key in view: a built-in field, an attribute Loco sets, text that can't be a key, or a plain attribute. */
export function queryKeyKind(key: string, view: "logs" | "traces"): QueryKeyKind {
	if (BUILTIN_KEYS[view].has(key)) return "builtin";
	if (!QUERY_KEY_RE.test(key)) return "invalid";
	return key.startsWith("loco.") ? "reserved" : "attribute";
}

/** Why an attribute key can't be filtered with key:value in view, or null when it can. */
export function queryKeyReason(key: string, view: "logs" | "traces"): string | null {
	switch (queryKeyKind(key, view)) {
		case "builtin":
			return `${key} is a built-in field, not this attribute`;
		case "reserved":
			return `Loco sets ${key}; filter with ${RESERVED_HINT[view]}`;
		case "invalid":
			return `${key} can't be written as a query key`;
		case "attribute":
			return null;
	}
}

const PATH_NAME_RE = new RegExp(String.raw`^[\p{L}\p{N}_\-/]+$`, "u");

const WHOLE_NUMBER_RE = /^-?\d+$/;

/** The scalar values of a JSON message body, each with the @path that reads it, as in @user.id or @roles[0]; members whose name a path can't write are left out. A whole number keeps the digits the body wrote, which JSON.parse rounds past 2^53. */
export function messagePaths(body: string): [path: string, value: string][] {
	if (!body.trimStart().startsWith("{")) return [];
	try {
		return pathsOf(
			JSON.parse(body, (_key, value: unknown, context?: { source?: string }) =>
				typeof value === "number" && WHOLE_NUMBER_RE.test(context?.source ?? "") ? context?.source : value,
			),
			"",
		);
	} catch {
		return [];
	}
}

function pathsOf(json: unknown, path: string): [path: string, value: string][] {
	if (Array.isArray(json)) {
		return path === "" ? [] : json.flatMap((v, i) => pathsOf(v, `${path}[${String(i)}]`));
	}
	if (json !== null && typeof json === "object") {
		return Object.entries(json).flatMap(([name, v]) =>
			PATH_NAME_RE.test(name) ? pathsOf(v, path === "" ? `@${name}` : `${path}.${name}`) : [],
		);
	}
	const scalar = typeof json === "string" || typeof json === "number" || typeof json === "boolean";
	return path !== "" && scalar ? [[path, String(json)]] : [];
}

/** Writes value as a query value that matches it exactly. */
export function quoteValue(value: string): string {
	return BARE_VALUE_RE.test(value) && !value.includes("..")
		? value
		: `"${value.replaceAll("\\", "\\\\").replaceAll('"', '\\"')}"`;
}

const COMPARISON_RE = /^(?:(?:>=?|<=?)-?\d+(?:\.\d+)?|-?\d+(?:\.\d+)?\.\.-?\d+(?:\.\d+)?)$/;

/** Writes a value of field key as the query reads it: a number field keeps a comparison (>N, >=N, <N, <=N, N..M) bare; every other value matches exactly, as quoteValue writes it. */
export function fieldValue(key: FieldKey, value: string): string {
	return fieldDef(key)?.number === true && COMPARISON_RE.test(value) ? value : quoteValue(value);
}

/** Reads a query value as the text it matches, without quotes. */
export function unquoteValue(value: string): string {
	return value.startsWith('"') ? value.slice(1, -1).replace(/\\(["\\])/g, "$1") : value;
}

/** The free-text terms of text that matching log bodies contain, for highlighting. */
export function searchWords(text: string): string[] {
	return [...text.replace(FIELD_RE, " ").matchAll(WORD_RE)].flatMap(([, neg, word = ""]) =>
		neg !== "" || word === "AND" || word === "OR" ? [] : [unquoteValue(word)],
	);
}

function tokStr(t: Token): string {
	return `${t.neg ? "-" : ""}${t.key}:${t.value}`;
}

const PIECE_RE = /"(?:[^"\\]|\\.)*"|["()]|\s+|[^\s"()]+/g;

/** The sides of q's top-level ORs, each as its terms that must all match; a group is one term. Null when a quote or parenthesis is unmatched. */
function alternatives(q: string): string[][] | null {
	let terms: string[] = [];
	const sides = [terms];
	let term = "";
	let depth = 0;
	const endTerm = () => {
		if (term === "OR") {
			terms = [];
			sides.push(terms);
		} else if (term !== "" && term !== "AND") terms.push(term);
		term = "";
	};
	for (const [piece] of q.matchAll(PIECE_RE)) {
		if (piece === '"') return null;
		const between = depth === 0;
		if (between && piece.trim() === "") {
			endTerm();
			continue;
		}
		const opensGroup = piece === "(" && term !== "-";
		if (between && opensGroup) endTerm();
		term += piece;
		if (piece === "(") depth++;
		if (piece !== ")") continue;
		depth--;
		if (depth < 0) return null;
		if (depth === 0) endTerm();
	}
	endTerm();
	return depth === 0 ? sides : null;
}

/** The terms of q that must all match; a query with an OR outside parentheses is one term. */
function queryTerms(q: string): string[] {
	const sides = alternatives(q);
	return sides?.length === 1 ? (sides[0] ?? []) : [q.trim()].filter(Boolean);
}

/** Joins queries that must all match, grouping each one with an OR outside parentheses. */
function allOf(queries: string[]): string {
	const parts = queries.map((q) => q.trim()).filter(Boolean);
	if (parts.length < 2) return parts.join("");
	return parts.map((q) => ((alternatives(q)?.length ?? 1) > 1 ? `(${q})` : q)).join(" ");
}

/** Joins tokens and text into one query. */
export function queryStr(tokens: Token[], text: string): string {
	return allOf([...tokens.map(tokStr), text]);
}

/** The values a query accepts for one field. */
interface Choice {
	key: string;
	values: string[];
}

/** Writes a term that matches any of the values, or nothing without values. */
export function choiceTerm(key: string, values: readonly string[]): string {
	const any = values.map((value) => `${key}:${quoteValue(value)}`).join(" OR ");
	return values.length > 1 ? `(${any})` : any;
}

/** Reads a term as choiceTerm writes it, or null when it says anything else. */
function readChoice(term: string): Choice | null {
	const sides = alternatives(term.startsWith("(") ? term.slice(1, -1) : term);
	const fields = (sides ?? []).map((side) => {
		const { tokens, text } = parseQuery(side.join(" "));
		return tokens.length === 1 && text === "" ? tokens[0] : undefined;
	});
	const key = fields[0]?.key;
	if (key === undefined) return null;
	const values: string[] = [];
	for (const field of fields) {
		if (field?.key !== key) return null;
		if (field.neg || !isExact(field.value)) return null;
		values.push(unquoteValue(field.value));
	}
	return { key, values: [...new Set(values)] };
}

/** Whether a written value matches one value: no prefix, comparison or range. */
function isExact(value: string): boolean {
	return value.startsWith('"') || quoteValue(value) === value;
}

/** The values q accepts for each of keys, or null when q says anything a choice per key can't. */
export function readChoices<K extends string>(q: string, keys: readonly K[]): Record<K, string[]> | null {
	const chosen = Object.fromEntries(keys.map((key) => [key, []])) as unknown as Record<K, string[]>;
	const sole = readChoice(q);
	const choices = sole === null ? queryTerms(q).map(readChoice) : [sole];
	for (const choice of choices) {
		const key = keys.find((k) => k === choice?.key);
		if (choice === null || key === undefined) return null;
		const repeated = chosen[key].length > 0;
		if (repeated) return null;
		chosen[key] = choice.values;
	}
	return chosen;
}

/** The values the one choice of key in q accepts; none without a choice or with several. */
export function chosenValues(q: string, key: string): string[] {
	const choices = queryTerms(q)
		.map(readChoice)
		.filter((choice) => choice?.key === key);
	return choices.length === 1 ? (choices[0]?.values ?? []) : [];
}

/** q with its choices of key replaced by one of values. */
export function withChoice(q: string, key: string, values: readonly string[]): string {
	const others = queryTerms(q).filter((term) => readChoice(term)?.key !== key);
	return allOf([...others, choiceTerm(key, values)]);
}

/** q with value added to its choice of key, or null when q has no choice of key or value matches more than itself. */
export function withAnotherChoice(q: string, key: string, value: string): string | null {
	const chosen = chosenValues(q, key);
	if (chosen.length === 0 || !isExact(value)) return null;
	return withChoice(q, key, [...new Set([...chosen, unquoteValue(value)])]);
}

/** `query` narrowed to the lines of any of the named resources; every resource when none are named. */
export function withResources(query: string, names: readonly string[]): string {
	return allOf([choiceTerm("resource", names), query]);
}

/** Splits a query into chips and text. A query with AND, OR or parentheses stays whole text, so its order holds. */
export function parseQuery(q: string): { tokens: Token[]; text: string } {
	if (hasBoolean(q)) return { tokens: [], text: q.replace(/\s+/g, " ").trim() };
	const tokens: Token[] = [];
	let text = "";
	let from = 0;
	// Matching on the masked query keeps field-shaped words inside quoted phrases out of the chips.
	for (const m of maskPhrases(q).matchAll(TOKEN_RE)) {
		const end = m.index + m[0].length;
		const key = m[2] ?? "";
		tokens.push({ neg: m[1] === "-", key: KEY_ALIASES[key] ?? key, value: q.slice(end - (m[3]?.length ?? 0), end) });
		text += q.slice(from, m.index);
		from = end;
	}
	return { tokens, text: (text + q.slice(from)).replace(/\s+/g, " ").trim() };
}

/** Replaces the inside of each quoted phrase with x, keeping every position and the quotes. */
function maskPhrases(text: string): string {
	return text.replace(QUOTED_RE, (phrase) => `"${"x".repeat(phrase.length - 2)}"`);
}

/** Whether position index of text sits inside a quote that is still open. */
export function insideOpenQuote(text: string, index: number): boolean {
	return (maskPhrases(text.slice(0, index)).match(/"/g)?.length ?? 0) % 2 === 1;
}

export interface Query {
	tokens: Token[];
	text: string;
}

// q holds the query text; r is a comma list of resource names that resource links set.
export const QUERY_PARSERS = {
	q: createParser<Query>({
		parse: parseQuery,
		serialize: ({ tokens, text }) => queryStr(tokens, text),
		eq: (a, b) => queryStr(a.tokens, a.text) === queryStr(b.tokens, b.text),
	}).withDefault({ tokens: [], text: "" }),
	r: parseAsArrayOf(parseAsString).withDefault([]),
};

export function queryValues(tokens: Token[], text: string): { q: Query; r: null } {
	return { q: { tokens, text }, r: null };
}

/** The query of a URL in view: the resources r names join q. */
export function toQuery({ q, r }: { q: Query; r: string[] }, view?: ObservabilityView): Query {
	const names = r.filter(Boolean);
	// Events matches either of two terms of one field and reads no groups.
	if (names.length > 1 && view !== "events") return { tokens: q.tokens, text: withResources(q.text, names) };
	const named = names.map((value): Token => ({
		neg: false,
		key: "resource",
		value: quoteValue(value),
	}));
	return { tokens: [...named, ...q.tokens], text: q.text };
}

// The fields several views give the same meaning, and the views that do.
const SHARED_FIELDS: Record<"workspace" | "installation", Record<string, ObservabilityView[]>> = {
	workspace: { resource: ALL_VIEWS, region: REGION_VIEWS, replica: ["logs", "metrics"] },
	installation: {
		component: SYSTEM_VIEWS,
		cluster: SYSTEM_VIEWS,
		node: SYSTEM_VIEWS,
		region: REGION_VIEWS,
		replica: ["logs", "metrics"],
	},
};

/** The keys of the fields in a query. */
export function fieldKeys(q: string): string[] {
	return [...maskPhrases(q).matchAll(FIELD_RE)].map(([, key = ""]) => key);
}

/** Whether a term is only key:value fields, with no text to search. */
function onlyFields(term: string): boolean {
	const rest = maskPhrases(term).replace(FIELD_RE, " ");
	return [...rest.matchAll(WORD_RE)].every(([word]) => word === "-" || word === "AND" || word === "OR");
}

/** The query a jump from one view to another keeps: the terms whose every field both views read alike, each as written. */
export function carriedQuery(
	from: ObservabilityView,
	to: ObservabilityView,
	q: string,
	installation = false,
): string | null {
	if (from === to) return q || null;
	const shared = SHARED_FIELDS[installation ? "installation" : "workspace"];
	const readAlike = (key: string) => shared[key]?.includes(from) === true && shared[key].includes(to);
	const kept = queryTerms(q).filter((term) => onlyFields(term) && fieldKeys(term).every(readAlike));
	// Events writes a choice as repeated terms, which match either; the other views write it as a group.
	if (to === "events") return kept.flatMap(repeatedTerms).join(" ") || null;
	if (from !== "events") return kept.join(" ") || null;
	const values = Map.groupBy(
		kept.flatMap((term) => readChoice(term) ?? []),
		(choice) => choice.key,
	);
	const choices = [...values].map(([key, list]) => choiceTerm(key, [...new Set(list.flatMap((c) => c.values))]));
	return [...choices, ...kept.filter((term) => readChoice(term) === null)].join(" ") || null;
}

/** A term as Events reads it: a choice as one term per value, and no other group. */
function repeatedTerms(term: string): string[] {
	const choice = readChoice(term);
	if (choice !== null) return choice.values.map((value) => choiceTerm(choice.key, [value]));
	return hasBoolean(term) ? [] : [term];
}

export function sameToken(a: Token, b: Token): boolean {
	return a.key === b.key && a.neg === b.neg && a.value.toLowerCase() === b.value.toLowerCase();
}

/** Adds t to tokens, replacing its opposite; tokens already holding t stay as they are. */
export function withToken(tokens: Token[], t: Token): Token[] {
	if (tokens.some((x) => sameToken(x, t))) return tokens;
	return [...tokens.filter((x) => !(x.key === t.key && x.value === t.value)), t];
}

export interface TokenSupport {
	ok: boolean;
	reason: string;
}

const SUPPORTED: TokenSupport = { ok: true, reason: "" };

// The API parses the query for these views, so any field applies.
const QUERY_VIEWS = new Set<ObservabilityView>(["logs", "metrics", "traces"]);

export function tokenSupport(view: ObservabilityView, tokens: Token[]): TokenSupport[] {
	return tokens.map((t) => {
		if (t.key.startsWith("@") && view !== "logs") {
			return { ok: false, reason: `${t.key} reads a log line's JSON message; ${view} have no message` };
		}
		if (QUERY_VIEWS.has(view)) return SUPPORTED;
		const def = fieldDef(t.key);
		if (!def?.views.includes(view)) {
			return { ok: false, reason: `${t.key} doesn't apply to ${view}` };
		}
		if (t.neg && !def.negate.includes(view)) return { ok: false, reason: `Excluding ${t.key} isn't supported yet` };
		return SUPPORTED;
	});
}

export function liveTokens(view: ObservabilityView, tokens: Token[], key: FieldKey): Token[] {
	const support = tokenSupport(view, tokens);
	return tokens.filter((t, i) => t.key === key && support[i]?.ok === true);
}

/** A query the API rejected; position counts characters of query from 1. */
export interface QueryError {
	query: string;
	message: string;
	position: number;
}

/** Reads the API's rejection of query, or null when error is not one. */
export function queryError(error: Error, query: string): QueryError | null {
	if (!(error instanceof ConnectError) || error.code !== Code.InvalidArgument) return null;
	const violation = error
		.findDetails(BadRequestSchema)
		.flatMap((d) => d.fieldViolations)
		.find((v) => v.field === "query");
	const info = error.findDetails(ErrorInfoSchema).find((d) => d.reason === "QUERY_SYNTAX");
	const position = Number(info?.metadata["position"]);
	if (violation === undefined || !Number.isInteger(position)) return null;
	return { query, message: violation.description, position };
}

export interface BackendQuery {
	query: string;
	resourceIds: string[];
	allEnvironments: boolean;
	impossible: boolean;
}

/** Whether every line q matches names its build; build logs belong to no environment. */
function namesBuild(q: string): boolean {
	const named = (term: string) =>
		term.startsWith("(")
			? namesBuild(term.slice(1, -1))
			: parseQuery(term).tokens.some((t) => t.key === "build" && !t.neg);
	return alternatives(q)?.every((side) => side.some(named)) ?? false;
}

/** The logs request for a query: the API parses the text; the scope comes from the caller's grants. */
export function buildBackendQuery(tokens: Token[], text: string, scopedResourceIds: string[] | null): BackendQuery {
	const resourceIds = scopedResourceIds ?? [];
	const query = queryStr(tokens, text);
	return {
		query,
		resourceIds,
		allEnvironments: namesBuild(query),
		impossible: scopedResourceIds !== null && resourceIds.length === 0,
	};
}

const RECENT_KEY_PREFIX = "loco:recent-queries:v1";
const RECENT_VIEWS = new Set<ObservabilityView>(["logs", "metrics", "traces"]);
const RECENT_KEEP = 8;
const RECENT_SHOWN = 5;

export interface RecentQuery {
	q: string;
	ts: number;
}

function isRecentQuery(x: unknown): x is RecentQuery {
	return (
		typeof x === "object" && x !== null && "q" in x && "ts" in x && typeof x.q === "string" && typeof x.ts === "number"
	);
}

export function recentQueries(v: unknown): RecentQuery[] {
	return Array.isArray(v) && v.every(isRecentQuery) ? v : [];
}

export function recentKey(orgId: string, workspaceId: string, view: ObservabilityView): string | null {
	return RECENT_VIEWS.has(view) ? `${RECENT_KEY_PREFIX}:${orgId}/${workspaceId}:${view}` : null;
}

export function recentQuery(view: ObservabilityView, tokens: Token[], text: string): string {
	const support = tokenSupport(view, tokens);
	return queryStr(
		tokens.filter((_, i) => support[i]?.ok === true),
		text,
	);
}

export function addRecent(list: RecentQuery[], q: string, ts: number): RecentQuery[] {
	return [{ q, ts }, ...list.filter((r) => r.q !== q)].slice(0, RECENT_KEEP);
}

export function shownRecent(list: RecentQuery[], current: string, pinned: string[]): RecentQuery[] {
	return list.filter((r) => r.q !== current && !pinned.includes(r.q)).slice(0, RECENT_SHOWN);
}
