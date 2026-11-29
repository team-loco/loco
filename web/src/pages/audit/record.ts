import { toJson } from "@bufbuild/protobuf";
import { ValueSchema, type Value } from "@bufbuild/protobuf/wkt";
import type { AuditRecord } from "@gen/loco/audit/v1/audit_pb";

/** How the principal authenticated, such as "via token ci" or "via CLI"; empty for Loco itself. */
export function credentialText(record: AuditRecord): string {
	const name = record.credential?.name ?? "";
	switch (record.credential?.type ?? "") {
		case "api_token": {
			return name === "" ? "via an API token" : `via token ${name}`;
		}
		case "cli_session": {
			return "via CLI";
		}
		case "session": {
			return "via the dashboard";
		}
		default: {
			return "";
		}
	}
}

export interface Outcome {
	/** "Denied", "Denied ×11" or "Failed". */
	label: string;
	tone: "bad" | "warn";
	reason: string;
}

/** The mark for a record that did not succeed; null for one that did. */
export function outcomeMark(record: AuditRecord): Outcome | null {
	const reason = record.outcomeReason;
	if (record.outcome === "denied") {
		const times = record.repeatCount > 1 ? ` ×${record.repeatCount.toString()}` : "";
		return { label: `Denied${times}`, tone: "bad", reason };
	}
	if (record.outcome === "failed") return { label: "Failed", tone: "warn", reason };
	return null;
}

export interface FieldChange {
	field: string;
	before: string;
	after: string;
}

function show(value: Value | undefined): string {
	if (value === undefined) return "none";
	const json = toJson(ValueSchema, value);
	if (json === null || json === "") return "none";
	return typeof json === "string" ? json : JSON.stringify(json);
}

/** The fields an update changed, by name; secret values arrive masked. */
export function fieldChanges(record: AuditRecord): FieldChange[] {
	return Object.entries(record.changes)
		.toSorted(([a], [b]) => a.localeCompare(b))
		.map(([field, change]) => ({ field, before: show(change.before), after: show(change.after) }));
}
