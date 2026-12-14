import type { LogEntry } from "@gen/loco/observability/v1/observability_pb";

import { formatIsoTimestamp, tsMs, type TimePreferences } from "@/lib/time";
import { REPLICA_ATTRIBUTE } from "@/lib/replica";
import { formatShortId } from "@/lib/utils";

import type { ObsResource } from "./context";
import { isJsonObject, type JsonObject } from "./format";
import { renderTemplate } from "./message-template";
import { parsedContainer } from "./parsed-log-json";
import { BUILD_ID_LABEL, logLevel, type Level } from "./query";

export interface LogRow {
	key: string;
	ts: number;
	level: Level;
	resourceId: string;
	/** The Loco resource's name; in the installation scope, the component. */
	resourceName: string;
	/** Whether the line is Loco's own telemetry, which has components and clusters instead of resources. */
	installation: boolean;
	color: string;
	replica: string;
	region: string;
	build: string;
	entry: LogEntry;
	/** The body with its {name} placeholders filled from the log attributes. */
	message: string;
	/** The body as a JSON object with its numbers as JavaScript numbers; null when the body is not one. */
	json: JsonObject | null;
	/** The same object with every number kept as written. */
	exactJson: unknown;
}

function attributesKey(attributes: Record<string, string>): string {
	return JSON.stringify(Object.entries(attributes).toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
}

function hashString(s: string): string {
	let h = 0;
	for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) | 0;
	return (h >>> 0).toString(36);
}

/** The resource attributes Loco's own telemetry names its component and cluster by. */
export const COMPONENT_ATTRIBUTE = "service.name";
export const CLUSTER_ATTRIBUTE = "loco.cluster.id";

/** The value with each number kept as written turned back into a JavaScript number. */
function withNumbers(value: unknown): unknown {
	if (JSON.isRawJSON(value)) return Number(value.rawJSON);
	if (Array.isArray(value)) return value.map(withNumbers);
	if (value !== null && typeof value === "object") {
		return Object.fromEntries(Object.entries(value).map(([key, v]) => [key, withNumbers(v)]));
	}
	return value;
}

export function toRows(entries: LogEntry[], resourceById: Map<string, ObsResource>, installation = false): LogRow[] {
	const seen = new Map<string, number>();
	const rows: LogRow[] = [];
	for (const entry of entries) {
		const ts = tsMs(entry.timestamp);
		const replica = entry.resourceAttributes[REPLICA_ATTRIBUTE] ?? "";
		const scope = JSON.stringify([entry.scopeName, entry.scopeVersion]);
		const base = `${entry.timestamp?.seconds.toString() ?? "0"}.${String(entry.timestamp?.nanos ?? 0)}|${entry.resourceId}|${replica}|${hashString(entry.body)}|${scope}|${hashString(attributesKey(entry.resourceAttributes))}|${hashString(attributesKey(entry.logAttributes))}|${entry.traceId}|${entry.spanId}`;
		const n = seen.get(base) ?? 0;
		seen.set(base, n + 1);
		const exactJson = parsedContainer(entry.body);
		const isObject = isJsonObject(exactJson);
		const res = resourceById.get(entry.resourceId);
		rows.push({
			key: `${base}#${String(n)}`,
			ts,
			level: logLevel(entry.level),
			resourceId: entry.resourceId,
			resourceName: installation
				? (entry.resourceAttributes[COMPONENT_ATTRIBUTE] ?? "")
				: (res?.slug ?? formatShortId(entry.resourceId)),
			installation,
			color: res?.color ?? "var(--fg4)",
			replica,
			region: entry.resourceAttributes["loco.region"] ?? "",
			build: entry.resourceAttributes[BUILD_ID_LABEL] ?? "",
			entry,
			message: renderTemplate(entry.body, entry.logAttributes),
			json: isObject ? (withNumbers(exactJson) as JsonObject) : null,
			exactJson: isObject ? exactJson : null,
		});
	}
	return rows;
}

export function visibleLogRows(batch: LogRow[], tail: LogRow[], paused: LogRow[] | null = null): LogRow[] {
	if (paused !== null) return paused;
	const batchKeys = new Set(batch.map((row) => row.key));
	return [...tail.filter((row) => !batchKeys.has(row.key)), ...batch].toSorted((a, b) => b.ts - a.ts);
}

/** The row as the JSON the copy actions write; ids the line does not carry are left out. */
export function logJson(row: LogRow, pref: TimePreferences): string {
	const e = row.entry;
	return JSON.stringify(
		{
			timestamp: formatIsoTimestamp(row.ts, pref),
			level: row.level,
			message: row.json === null ? row.message : row.exactJson,
			[row.installation ? "component" : "resource"]: row.resourceName,
			replica: row.replica,
			region: row.region,
			...(e.traceId === "" ? {} : { trace_id: e.traceId }),
			...(e.spanId === "" ? {} : { span_id: e.spanId }),
			resource_attributes: e.resourceAttributes,
			log_attributes: e.logAttributes,
			scope_name: e.scopeName,
			scope_version: e.scopeVersion,
		},
		null,
		2,
	);
}

/** The message as the detail view shows it: a JSON body indented, its numbers as written. */
export function logMessageText(row: LogRow): string {
	if (row.json === null) return row.message;
	return JSON.stringify(row.exactJson, null, 2);
}

/** The message as the copy actions write it: the body exactly as the line carried it. */
export function logMessageSource(row: LogRow): string {
	return row.json === null ? row.message : row.entry.body;
}

/** The resource and log attribute keys the rows carry, each once. */
export function logAttributeKeys(rows: LogRow[]): string[] {
	return [
		...new Set(
			rows.flatMap((row) => [...Object.keys(row.entry.resourceAttributes), ...Object.keys(row.entry.logAttributes)]),
		),
	];
}
