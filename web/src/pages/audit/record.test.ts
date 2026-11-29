import { create } from "@bufbuild/protobuf";
import { ValueSchema } from "@bufbuild/protobuf/wkt";
import { AuditRecordSchema, ChangeSchema, CredentialSchema } from "@gen/loco/audit/v1/audit_pb";
import { expect, test } from "bun:test";

import { credentialText, fieldChanges, outcomeMark } from "./record";

function record(fields: Parameters<typeof create<typeof AuditRecordSchema>>[1]) {
	return create(AuditRecordSchema, fields);
}

test("the credential reads as how the principal signed in", () => {
	const via = (type: string, name = "") =>
		credentialText(record({ credential: create(CredentialSchema, { type, name }) }));
	expect(via("api_token", "ci")).toBe("via token ci");
	expect(via("api_token")).toBe("via an API token");
	expect(via("cli_session")).toBe("via CLI");
	expect(via("session")).toBe("via the dashboard");
	expect(via("none")).toBe("");
	expect(credentialText(record({}))).toBe("");
});

test("a denied record shows its repeat count above one, and a failed one is marked", () => {
	expect(outcomeMark(record({ outcome: "succeeded" }))).toBeNull();
	expect(outcomeMark(record({ outcome: "denied", repeatCount: 1, outcomeReason: "needs admin" }))).toEqual({
		label: "Denied",
		tone: "bad",
		reason: "needs admin",
	});
	expect(outcomeMark(record({ outcome: "denied", repeatCount: 11 }))?.label).toBe("Denied ×11");
	expect(outcomeMark(record({ outcome: "failed" }))?.label).toBe("Failed");
});

test("changes list each field with its before and after, sorted by field", () => {
	const value = (kind: "stringValue" | "numberValue", v: string | number) =>
		create(ValueSchema, { kind: { case: kind, value: v } as never });
	const changes = fieldChanges(
		record({
			changes: {
				replicas: create(ChangeSchema, { before: value("numberValue", 1), after: value("numberValue", 3) }),
				description: create(ChangeSchema, { after: value("stringValue", "Checkout") }),
				token: create(ChangeSchema, {
					before: value("stringValue", "[masked]"),
					after: value("stringValue", "[masked]"),
				}),
			},
		}),
	);
	expect(changes).toEqual([
		{ field: "description", before: "none", after: "Checkout" },
		{ field: "replicas", before: "1", after: "3" },
		{ field: "token", before: "[masked]", after: "[masked]" },
	]);
});
