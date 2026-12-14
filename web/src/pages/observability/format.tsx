import type { ReactNode } from "react";

import { cn } from "@/lib/utils";

import type { Level } from "./query";

export const LEVEL_LABEL: Record<Level, string> = {
	error: "Error",
	warn: "Warning",
	info: "Info",
	debug: "Debug",
};

export interface LevelStyle {
	badge: string;
	body: string;
	dot: string;
}

export function levelStyle(level: Level): LevelStyle {
	switch (level) {
		case "error":
			return {
				badge: "bg-bad-bg text-bad-fg",
				body: "text-bad-fg",
				dot: "bg-err",
			};
		case "warn":
			return {
				badge: "bg-warn-bg text-warn-fg",
				body: "text-foreground",
				dot: "bg-lv-warn",
			};
		case "info":
			return {
				badge: "bg-info-bg text-info-fg",
				body: "text-foreground",
				dot: "bg-lv-info",
			};
		case "debug":
			return {
				badge: "text-fg3 shadow-[inset_0_0_0_1px_var(--line)]",
				body: "text-fg3",
				dot: "bg-lv-debug",
			};
	}
}

export function LevelBadge({ level }: { level: Level }) {
	return (
		<span
			data-level-badge={level}
			className={cn(
				"inline-flex h-[19px] items-center rounded-[5px] px-[7px] font-sans text-[11.5px] font-medium whitespace-nowrap",
				levelStyle(level).badge,
			)}
		>
			{LEVEL_LABEL[level]}
		</span>
	);
}

export type JsonObject = Record<string, unknown>;

function isJsonObject(v: unknown): v is JsonObject {
	return v !== null && typeof v === "object" && !Array.isArray(v);
}

export function parseJsonMsg(s: string): JsonObject | null {
	const t = s.trim();
	if (!/^[[{]/.test(t)) return null;
	try {
		const v: unknown = JSON.parse(t);
		return isJsonObject(v) ? v : null;
	} catch {
		return null;
	}
}

function escapeRe(w: string): string {
	return w.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

let wordsRe: { key: string; re: RegExp } | null = null;

// A character of a word as log search reads it: an ASCII letter or digit, or any character outside ASCII.
const WORD_CHAR = String.raw`[0-9A-Za-z\u{80}-\u{10FFFF}]`;
const STARTS_WORD = new RegExp(`^${WORD_CHAR}`, "u");
const ENDS_WORD = new RegExp(`${WORD_CHAR}$`, "u");

/** A search term as log search matches it: whole words at each end that is a word character, ignoring the case of A to Z only. */
function wordPattern(word: string): string {
	const start = STARTS_WORD.test(word) ? `(?<!${WORD_CHAR})` : "";
	const end = ENDS_WORD.test(word) ? `(?!${WORD_CHAR})` : "";
	return start + escapeRe(word).replace(/[A-Za-z]/g, (c) => `[${c.toLowerCase()}${c.toUpperCase()}]`) + end;
}

function wordsRegExp(words: string[]): RegExp {
	const key = words.join("\n");
	if (wordsRe?.key !== key) wordsRe = { key, re: new RegExp(`(${words.map(wordPattern).join("|")})`, "gu") };
	return wordsRe.re;
}

function highlight(s: string, words: string[], keyBase: string): ReactNode[] {
	if (words.length === 0) return [s];
	return s.split(wordsRegExp(words)).map((p, i) =>
		i % 2 === 1 ? (
			<mark key={`${keyBase}-h${String(i)}`} className="rounded-[2px] bg-[rgba(234,179,8,0.35)] px-px text-inherit">
				{p}
			</mark>
		) : (
			p
		),
	);
}

// oxlint-disable-next-line no-control-regex
const SGR_RE = /(?:\u001b\[|\u009b)[\d:;]*m/g;

/** A log body as plain text, with ANSI colour codes removed and search words marked. */
export function bodyParts(source: string, words: string[]): ReactNode[] {
	return highlight(source.replace(SGR_RE, ""), words, "t");
}

const MAIN_KEYS = ["msg", "message", "event"];

function scalarString(v: unknown): string {
	if (typeof v === "string") return v;
	if (typeof v === "number" || typeof v === "boolean" || typeof v === "bigint") return String(v);
	if (v === null || v === undefined) return "null";
	return JSON.stringify(v);
}

function jsonValueColor(value: unknown): string {
	if (typeof value === "string") return "text-(--sh-string)";
	if (typeof value === "number") return "text-(--sh-class)";
	if (typeof value === "boolean" || value === null) return "text-(--sh-keyword)";
	return "text-fg4";
}

export function jsonPreview(obj: JsonObject, words: string[]): ReactNode[] {
	const mainKey = MAIN_KEYS.find((k) => k in obj);
	const main = mainKey !== undefined ? obj[mainKey] : undefined;
	const out: ReactNode[] = [
		<span
			key="tag"
			className="mr-2 inline-block rounded-[3px] bg-panel2 px-1 align-[1px] text-[10px] leading-[15px] font-semibold text-fg3"
		>
			JSON
		</span>,
	];
	if (main !== undefined) {
		out.push(
			<span key="m" className="mr-2.5">
				{bodyParts(scalarString(main), words)}
			</span>,
		);
	}
	Object.entries(obj)
		.filter(([k]) => !MAIN_KEYS.includes(k))
		.forEach(([k, v], i) => {
			const isObj = v !== null && typeof v === "object";
			const vs = isObj ? "{…}" : scalarString(v);
			out.push(
				<span key={`r${String(i)}`} className="mr-2.5">
					<span className="text-(--sh-property)">{highlight(k, words, "key")}</span>
					<span className="text-(--sh-sign)">=</span>
					<span className={jsonValueColor(v)}>{highlight(vs, words, "value")}</span>
				</span>,
			);
		});
	return out;
}
