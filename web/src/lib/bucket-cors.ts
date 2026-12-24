import { create } from "@bufbuild/protobuf";
import { BucketCorsRuleSchema, type BucketCorsRule } from "@gen/loco/deployment/v1/bucket_pb";

export const CORS_METHODS = ["GET", "HEAD", "PUT", "POST", "DELETE"];
export const MAX_CORS_RULES = 10;
const MAX_ORIGINS = 20;
const MAX_ORIGIN_LENGTH = 255;
const MAX_HEADERS = 20;
const MAX_AGE_LIMIT = 86_400;

/** A CORS rule as typed: origins and headers as text separated by commas or spaces, the max age in seconds as text. */
export interface CorsDraft {
	/** Tells the form's rows apart; never sent. */
	id: string;
	origins: string;
	methods: readonly string[];
	requestHeaders: string;
	exposedHeaders: string;
	maxAge: string;
}

export function corsDraft(rule: BucketCorsRule, id: string): CorsDraft {
	return {
		id,
		origins: rule.origins.join(", "),
		methods: rule.methods,
		requestHeaders: rule.requestHeaders.join(", "),
		exposedHeaders: rule.exposedHeaders.join(", "),
		maxAge: String(rule.maxAgeSeconds ?? ""),
	};
}

function entries(text: string): string[] {
	return text.split(/[\s,]+/).filter((entry) => entry !== "");
}

/** Origins as a browser sends them: lowercase, without the trailing slash a copied address has. */
function origins(text: string): string[] {
	return entries(text).map((origin) => origin.toLowerCase().replace(/\/$/, ""));
}

const ORIGIN =
	/^([*]|[a-z][a-z0-9+.-]*:\/\/([a-z0-9._-]+(:([0-9]{1,5}|[*]))?|[a-z0-9._-]*[*][a-z0-9._-]*(:[0-9]{1,5})?))$/;
const HEADER = /^[A-Za-z0-9._-]{1,100}$/;
const TOO_MANY_HEADERS = `Enter at most ${MAX_HEADERS} headers.`;

export interface CorsProblems {
	origins?: string;
	methods?: string;
	requestHeaders?: string;
	exposedHeaders?: string;
	maxAge?: string;
}

export function corsProblems(rule: CorsDraft): CorsProblems {
	const problems: CorsProblems = {};
	const typed = origins(rule.origins);
	if (typed.length === 0) problems.origins = "Enter an origin such as https://app.example.com.";
	else if (!typed.every((origin) => ORIGIN.test(origin)))
		problems.origins = "Use origins such as https://app.example.com, with no path and at most one *.";
	else if (typed.some((origin) => origin.length > MAX_ORIGIN_LENGTH))
		problems.origins = `Use origins of at most ${MAX_ORIGIN_LENGTH} characters.`;
	else if (typed.length > MAX_ORIGINS) problems.origins = `Enter at most ${MAX_ORIGINS} origins in one rule.`;
	if (rule.methods.length === 0) problems.methods = "Choose at least one method.";
	const requested = entries(rule.requestHeaders);
	if (!requested.every((header) => header === "*" || HEADER.test(header)))
		problems.requestHeaders = "Use header names such as content-type, or * for any header.";
	else if (requested.length > MAX_HEADERS) problems.requestHeaders = TOO_MANY_HEADERS;
	const exposed = entries(rule.exposedHeaders);
	if (!exposed.every((header) => HEADER.test(header)))
		problems.exposedHeaders = "Use header names such as ETag. * is not allowed here.";
	else if (exposed.length > MAX_HEADERS) problems.exposedHeaders = TOO_MANY_HEADERS;
	if (Number(rule.maxAge) > MAX_AGE_LIMIT) problems.maxAge = "Enter at most 86400 seconds, which is one day.";
	return problems;
}

export function sameCors(a: readonly CorsDraft[], b: readonly CorsDraft[]): boolean {
	const typed = (rules: readonly CorsDraft[]) => JSON.stringify(rules.map((rule) => ({ ...rule, id: "" })));
	return typed(a) === typed(b);
}

export function corsMissesOrigin(rules: readonly CorsDraft[]): boolean {
	return rules.some((rule) => entries(rule.origins).length === 0);
}

export function corsValid(rules: readonly CorsDraft[]): boolean {
	return rules.every((rule) => Object.keys(corsProblems(rule)).length === 0);
}

/** The rules to send; the API fills a field left empty. Call only when `corsValid`. */
export function corsToSpec(rules: readonly CorsDraft[]): BucketCorsRule[] {
	return rules.map((rule) =>
		create(BucketCorsRuleSchema, {
			origins: origins(rule.origins),
			methods: [...rule.methods],
			requestHeaders: entries(rule.requestHeaders),
			exposedHeaders: entries(rule.exposedHeaders),
			maxAgeSeconds: rule.maxAge === "" ? undefined : Number(rule.maxAge),
		}),
	);
}
