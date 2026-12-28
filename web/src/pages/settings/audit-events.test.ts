import { expect, test } from "bun:test";
import type { JsonObject } from "@bufbuild/protobuf";
import { auditActor, auditDetail, auditLabel, typesIn } from "./audit-events";

/** The actor fields of an audit row, empty unless given. */
function actor(fields: Partial<Parameters<typeof auditActor>[0]>): Parameters<typeof auditActor>[0] {
	return { actorType: "", actorId: "", actorName: "", actorEmail: "", actorTokenType: "", ...fields };
}

test("uses the returned actor identity without organization members", () => {
	const wren = actor({
		actorType: "user",
		actorName: "Wren Workspace",
		actorEmail: "wren@example.test",
	});
	expect(auditActor(wren)).toEqual({ name: "Wren Workspace", detail: "wren@example.test" });
	expect(auditActor(actor({ actorType: "user" }))).toEqual({
		name: "Deleted user",
		detail: "",
	});
});

test("role changes appear in the access audit filter", () => {
	expect(auditLabel("org_member.role_changed")).toBe("Changed an organization member’s role");
	expect(typesIn("access")).toContain("org_member.role_changed");
});

test("app domains read as public or internal", () => {
	const app = { domainSource: "app" };
	expect(auditLabel("domain.created", app)).toBe("Made a resource public");
	expect(auditLabel("domain.deleted", app)).toBe("Made a resource internal");
	expect(auditLabel("domain.created")).toBe("Added a domain");
});

test("names an API token by its recorded name and owner kind, also after deletion", () => {
	const token = actor({ actorType: "api_token", actorName: "ci", actorTokenType: "workspace" });
	expect(auditActor(token)).toEqual({ name: "ci", detail: "Workspace token" });
	expect(auditActor(actor({ actorType: "api_token" }))).toEqual({
		name: "Deleted token",
		detail: "API token",
	});
});

test("workspace updates say what changed", () => {
	const summary = (data: JsonObject) => {
		const event = { type: "workspace.updated", subjectId: "", targetName: "acme", data };
		return `${auditLabel(event.type, data)} ${auditDetail(event, new Map()) ?? ""}`.trim();
	};
	expect(summary({ name: "acme-prod", old: { name: "acme" }, new: { name: "acme-prod" } })).toBe(
		"Renamed workspace acme → acme-prod",
	);
	const retention = (log: number | null, next: number | null) => ({
		name: "acme",
		old: { log_retention_days: log, trace_retention_days: 10, metric_retention_days: null },
		new: { log_retention_days: next, trace_retention_days: 10, metric_retention_days: null },
	});
	expect(summary(retention(7, 30))).toBe("Changed log retention 7 → 30 days");
	expect(summary(retention(7, null))).toBe("Changed log retention 7 days → org limit");
	expect(summary({ old: { description: "a" }, new: { description: "b" } })).toBe("Changed the workspace description");
	expect(
		summary({
			name: "acme-prod",
			old: { name: "acme", log_retention_days: null },
			new: { name: "acme-prod", log_retention_days: 30 },
		}),
	).toBe("Updated a workspace name acme → acme-prod, log retention org limit → 30 days");
	expect(summary({ name: "acme", old: { name: "acme" }, new: { name: "acme" } })).toBe("Updated a workspace");
});

test("bucket object events name the object and its bucket", () => {
	const detail = (type: string, data: JsonObject) =>
		auditDetail({ type, subjectId: "", targetName: "uploads", data }, new Map());
	for (const type of ["bucket_object.uploaded", "bucket_object.deleted", "bucket_object.link_created"]) {
		expect(detail(type, { key: "photos/cat.png" })).toBe("photos/cat.png in uploads");
		expect(detail(type, {})).toBeUndefined();
	}
});
