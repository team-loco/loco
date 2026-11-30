import { toJson, type JsonObject, type JsonValue } from "@bufbuild/protobuf";
import { ValueSchema, type Timestamp, type Value } from "@bufbuild/protobuf/wkt";
import type { AuditRecord } from "@gen/loco/audit/v1/audit_pb";

import { eventTypesQuery } from "@/lib/audit-query";
import { formatShortId } from "@/lib/utils";
import { hasBoolean } from "@/pages/observability/query";
import { DAY_MS, formatIsoDate, formatWeekdayDate, previousDay, type TimePreferences, tsMs } from "@/lib/time";
import {
	AUDIT_CATEGORIES,
	auditActor,
	auditDetail,
	auditLabel,
	text as dataText,
	type AuditActor,
	type AuditUser,
	typesIn,
} from "@/pages/settings/auditEvents";

import { credentialText, outcomeMark, type Outcome } from "./record";

export const RANGES = [
	{ value: "24h", label: "Past 24 hours", ms: DAY_MS },
	{ value: "7d", label: "Past 7 days", ms: 7 * DAY_MS },
	{ value: "30d", label: "Past 30 days", ms: 30 * DAY_MS },
	{ value: "90d", label: "Past 90 days", ms: 90 * DAY_MS },
] as const;

export type Range = (typeof RANGES)[number];

export const DEFAULT_RANGE: Range = RANGES[1];

export const PAGE_SIZES = [50, 100, 200] as const;

export const CATEGORIES = AUDIT_CATEGORIES.flatMap((c) =>
	c.value === "all" ? [] : [{ value: c.value, label: c.label, types: typesIn(c.value) }],
);

/** The Event filter button text: one type, whole categories by name, or the first type and a count. */
export function typesLabel(types: readonly string[]): string {
	const [first] = types;
	if (first === undefined) return "";
	if (types.length === 1) return auditLabel(first);
	const whole = CATEGORIES.filter((c) => c.types.every((t) => types.includes(t)));
	if (whole.reduce((n, c) => n + c.types.length, 0) === types.length) return whole.map((c) => c.label).join(", ");
	return `${auditLabel(first)} +${(types.length - 1).toString()}`;
}

export function toggleType(types: readonly string[], type: string): string[] {
	return types.includes(type) ? types.filter((t) => t !== type) : [...types, type];
}

/** Selects every type in the category, or clears them when all are already selected. */
export function toggleCategory(types: readonly string[], category: readonly string[]): string[] {
	const rest = types.filter((t) => !category.includes(t));
	return category.every((t) => types.includes(t)) ? rest : [...rest, ...category];
}

export function dayLabel(ms: number, nowMs: number, pref: TimePreferences): string {
	const day = formatIsoDate(ms, pref);
	if (day === formatIsoDate(nowMs, pref)) return "Today";
	if (day === formatIsoDate(previousDay(nowMs, pref), pref)) return "Yesterday";
	return formatWeekdayDate(ms, pref);
}

export const ACTOR_KINDS: Record<string, string> = {
	user: "Person",
	system: "Loco System",
	agent: "Cluster agent",
};

/** The Actor filter selects these by type: Loco has no actor ID, and cluster agents are one choice. */
export const TYPE_ACTORS = ["system", "agent"];

/**
 * The audit query for the toolbar filters and the search text; the actor is an actor ID or one of
 * TYPE_ACTORS. Search text that uses AND, OR or parentheses is grouped, so the filters apply to all of it.
 */
export function auditQuery(types: readonly string[], actor: string, search: string): string {
	const actorField = TYPE_ACTORS.includes(actor) ? "actor_type" : "actor";
	const filters = [eventTypesQuery(types), actor === "" ? "" : `@${actorField}:${actor}`].filter((p) => p !== "");
	const text = search.trim();
	return [...filters, filters.length > 0 && hasBoolean(text) ? `(${text})` : text].filter((p) => p !== "").join(" ");
}

/** An audit record in the row model's shape: the principal as actor, the target as subject, changes as old and new. */
export interface AuditEntry {
	record: AuditRecord;
	seq: bigint;
	id: string;
	type: string;
	orgId: string;
	orgName: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string;
	actorType: string;
	actorId: string;
	actorName: string;
	actorEmail: string;
	actorTokenType: string;
	actedAsOperator: boolean;
	subjectType: string;
	subjectId: string;
	requestId: string;
	data: JsonObject;
	createdAt: Timestamp | undefined;
}

export function auditEvent(record: AuditRecord): AuditEntry {
	const json = (value: Value | undefined): JsonValue => (value === undefined ? null : toJson(ValueSchema, value));
	const changes = Object.entries(record.changes);
	const data: JsonObject = { ...record.data };
	if (changes.length > 0) {
		data["old"] = Object.fromEntries(changes.map(([field, c]) => [field, json(c.before)]));
		data["new"] = Object.fromEntries(changes.map(([field, c]) => [field, json(c.after)]));
	}
	return {
		record,
		seq: record.seq,
		id: record.id,
		type: record.action,
		orgId: record.orgId,
		orgName: record.orgName,
		workspaceId: record.workspaceId,
		resourceId: record.resourceId,
		environmentId: record.environmentId,
		actorType: record.principal?.type ?? "",
		actorId: record.principal?.id ?? "",
		actorName: record.principal?.name ?? "",
		actorEmail: record.principal?.email ?? "",
		actorTokenType: record.tokenOwnerType,
		actedAsOperator: record.actedAsOperator,
		subjectType: record.target?.type ?? "",
		subjectId: record.target?.id ?? "",
		requestId: record.requestId,
		data,
		createdAt: record.occurredAt,
	};
}

export interface AuditRow {
	event: AuditEntry;
	ms: number;
	actor: AuditActor;
	label: string;
	detail: string;
	/** How the principal signed in, such as "via CLI". */
	credential: string;
	/** Set when the record is denied or failed. */
	outcome: Outcome | null;
	/** The organization name, or "Installation" for an event that belongs to none. */
	org: string;
	/** The workspace name, or "Organization" for an organization's own event. */
	workspace: string;
	resource: string;
	environment: string;
}

function orgLabel(event: AuditEntry, names: ReadonlyMap<string, string>): string {
	return event.orgName || (names.get(event.orgId) ?? formatShortId(event.orgId));
}

/** `names` maps the organization, workspace, resource and environment IDs the caller can read to their names. */
export function auditRow(
	event: AuditEntry,
	users: ReadonlyMap<string, AuditUser>,
	names: ReadonlyMap<string, string>,
): AuditRow {
	// A deleted resource has no live name; an event about it records the name it had.
	const name = (id: string) =>
		names.get(id) ?? (event.subjectId === id ? dataText(event.data, "name") : undefined) ?? formatShortId(id);
	const workspace = event.workspaceId === "" ? (event.orgId === "" ? "" : "Organization") : name(event.workspaceId);
	const resource = event.resourceId === "" ? "" : name(event.resourceId);
	return {
		event,
		ms: tsMs(event.createdAt),
		actor: auditActor(event),
		label: auditLabel(event.type, event.data),
		detail: auditDetail(event, users) ?? "",
		credential: credentialText(event.record),
		outcome: outcomeMark(event.record),
		org: event.orgId === "" ? "Installation" : orgLabel(event, names),
		workspace,
		resource,
		environment: event.environmentId === "" ? "" : name(event.environmentId),
	};
}

export interface OrgChoice {
	id: string;
	name: string;
}

/** The organization filter's choices: the listed organizations, then any other organization the shown events name that matches the search. */
export function orgFilterItems(listed: readonly OrgChoice[], rows: readonly AuditRow[], search: string): OrgChoice[] {
	const needle = search.trim().toLowerCase();
	const items = [...listed];
	for (const r of rows) {
		const id = r.event.orgId;
		const matches = r.org.toLowerCase().includes(needle);
		if (id !== "" && matches && !items.some((o) => o.id === id)) items.push({ id, name: r.org });
	}
	return items;
}
