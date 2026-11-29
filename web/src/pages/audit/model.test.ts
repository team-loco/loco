import { create } from "@bufbuild/protobuf";
import { AuditRecordSchema } from "@gen/loco/audit/v1/audit_pb";
import { expect, test } from "bun:test";

import { typesIn } from "@/pages/settings/auditEvents";

import { auditQuery, auditRow, orgFilterItems, toggleCategory, toggleType, typesLabel, type AuditEntry } from "./model";

/** An audit entry with the given fields and empty defaults. */
function entry(fields: Partial<Omit<AuditEntry, "record">>): AuditEntry {
	return {
		record: create(AuditRecordSchema),
		seq: 0n,
		id: "",
		type: "",
		orgId: "",
		orgName: "",
		workspaceId: "",
		resourceId: "",
		environmentId: "",
		actorType: "",
		actorId: "",
		actorName: "",
		actorEmail: "",
		actorTokenType: "",
		actedAsOperator: false,
		subjectType: "",
		subjectId: "",
		requestId: "",
		data: {},
		createdAt: undefined,
		...fields,
	};
}

test("the event filter names one type, whole categories, or the first type and a count", () => {
	expect(typesLabel([])).toBe("");
	expect(typesLabel(["token.created"])).toBe("Created an API token");
	expect(typesLabel([...typesIn("tokens"), ...typesIn("access")])).toBe("Access, Tokens");
	expect(typesLabel(["token.created", "deployment.created"])).toBe("Created an API token +1");
});

test("a category toggle selects every type in it, then clears them", () => {
	const tokens = typesIn("tokens");
	const some = toggleType([], "token.created");
	expect(toggleCategory(some, tokens).toSorted()).toEqual(tokens.toSorted());
	expect(toggleCategory(tokens, tokens)).toEqual([]);
	expect(toggleType(some, "token.created")).toEqual([]);
});

test("the toolbar filters and the search text become one audit query", () => {
	const id = "0198f2a4-6c1e-7c3b-9d4e-2f6a1b3c5d7e";
	expect(auditQuery([], "", "  ")).toBe("");
	expect(auditQuery([], "", "ada OR shop")).toBe("ada OR shop");
	expect(auditQuery(["token.created", "token.revoked"], "system", "")).toBe(
		"(@type:token.created OR @type:token.revoked) @actor_type:system",
	);
	expect(auditQuery([], id, " ada -@type:secret.* ")).toBe(`@actor:${id} ada -@type:secret.*`);
	expect(auditQuery(["token.created"], "", "ada OR shop")).toBe("(@type:token.created) (ada OR shop)");
});

test("rows name where an event happened from the IDs the caller can read", () => {
	const names = new Map([
		["w1", "storefront"],
		["r1", "web"],
		["e1", "production"],
	]);
	const deploy = entry({
		type: "deployment.created",
		workspaceId: "w1",
		resourceId: "r1",
		environmentId: "e1",
		actorType: "api_token",
		actorId: "t1",
		actorName: "ci",
		actorTokenType: "workspace",
	});
	expect(auditRow(deploy, new Map(), names)).toMatchObject({
		where: "storefront / web",
		resource: "web",
		environment: "production",
		actor: { name: "ci", detail: "Workspace token" },
	});
	const gone = entry({ type: "resource.deleted", workspaceId: "w1", resourceId: "0199aaaa-bbbb" });
	expect(auditRow(gone, new Map(), names).where).toBe("storefront / 0199aaaa");
	const named = entry({
		type: "resource.deleted",
		workspaceId: "w1",
		resourceId: "0199aaaa-bbbb",
		subjectId: "0199aaaa-bbbb",
		data: { name: "web-old" },
	});
	expect(auditRow(named, new Map(), names).where).toBe("storefront / web-old");
	const invited = entry({ type: "invitation.created", data: { email: "ana@example.com" } });
	expect(auditRow(invited, new Map(), names).detail).toBe("ana@example.com");
	const removedHook = entry({
		type: "webhook.deleted",
		workspaceId: "w1",
		data: { url: "https://x.test/h" },
	});
	expect(auditRow(removedHook, new Map(), names).detail).toBe("https://x.test/h");
	const orgEvent = auditRow(entry({ type: "org.updated", orgId: "o1" }), new Map(), new Map([["o1", "acme"]]));
	expect(orgEvent.where).toBe("Organization");
	expect(orgEvent.org).toBe("acme");
	expect(auditRow(entry({ type: "org.updated", orgId: "o2", orgName: "labs" }), new Map(), new Map()).org).toBe("labs");
	const installation = auditRow(entry({ type: "cluster.paused" }), new Map(), names);
	expect(
		auditRow(entry({ type: "org.updated", orgId: "0198f2a4-6c1e-7c3b-9d4e-2f6a1b3c5d7e" }), new Map(), names).org,
	).toBe("2f6a1b3c5d7e".slice(-8));
	expect(installation.org).toBe("Installation");
	expect(installation.where).toBe("");
});

test("the organization filter keeps a deleted organization the shown events still name", () => {
	const rows = [
		entry({ type: "org.updated", orgId: "o1", orgName: "acme" }),
		entry({ type: "org.deleted", orgId: "o2", orgName: "gone-co" }),
		entry({ type: "org.deleted", orgId: "o2", orgName: "gone-co" }),
		entry({ type: "cluster.paused" }),
	].map((event) => auditRow(event, new Map(), new Map()));
	expect(orgFilterItems([{ id: "o1", name: "acme" }], rows, "")).toEqual([
		{ id: "o1", name: "acme" },
		{ id: "o2", name: "gone-co" },
	]);
	expect(orgFilterItems([], rows, " GONE ")).toEqual([{ id: "o2", name: "gone-co" }]);
});
