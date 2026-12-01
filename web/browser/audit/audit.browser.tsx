import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { AuditRecordSchema, AuditService } from "@gen/loco/audit/v1/audit_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Audit } from "@/pages/Audit";
import { FakeApi, renderConsole } from "../fixture";

const records = ["resource.created", "resource.created", "webhook.deleted", "resource.scaled"].map((action, i) =>
	create(AuditRecordSchema, {
		id: `01a1c8b3-0000-7000-8000-00000000000${i}`,
		seq: BigInt(10 - i),
		action,
		orgId: "org-1",
		workspaceId: "ws-1",
		resourceId: "res-1",
		requestId: `request-${i}`,
		principal: { type: "user", id: "owner", name: "Olivia Owner", email: "owner@acme.test" },
		target: { type: "resource", id: "res-1", name: "checkout" },
		credential: { type: i === 2 ? "cli_session" : "session" },
		outcome: i === 2 ? "denied" : "succeeded",
		outcomeReason: i === 2 ? "needs workspace admin" : "",
		repeatCount: i === 2 ? 11 : 1,
		clientIp: "203.0.113.7",
		userAgent: i === 2 ? "loco-cli/1.4" : "Mozilla/5.0 (fixture)",
		occurredAt: timestampFromMs(Date.now() - 60_000 * (i + 1)),
		changes:
			i === 3
				? {
						"regions.local-1.replicas.max": {
							before: { kind: { case: "numberValue", value: 1 } },
							after: { kind: { case: "numberValue", value: 3 } },
						},
						WEBHOOK_SECRET_FOR_EXTERNAL_FULFILLMENT_PROVIDER_PRODUCTION_ACCOUNT: {
							before: { kind: { case: "stringValue", value: "[masked]" } },
							after: { kind: { case: "stringValue", value: "[masked]" } },
						},
					}
				: {},
	}),
);

function auditApi() {
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "owner", name: "Olivia Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({ scopes: [{ entityType: EntityType.ORGANIZATION, entityId: "org-1", scope: Scope.ADMIN }] }),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			listOrgMembers: () => ({ members: [] }),
		})
		.on(WorkspaceService, {
			listOrgWorkspaces: () => ({ workspaces: [{ id: "ws-1", orgId: "org-1", name: "shared" }] }),
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "shared" } }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({ environments: [{ id: "env-1", name: "production", slug: "production" }] }),
		})
		.on(ResourceService, { listWorkspaceResources: () => ({ resources: [{ id: "res-1", name: "checkout" }] }) })
		.on(ConfigService, { getConfig: () => ({}) })
		.on(AuditService, {
			listAudit: () => ({
				records,
				totalCount: records.length,
				facets: [
					{ key: "type", values: [{ value: "resource.created", count: 2 }] },
					{ key: "actor", values: [{ value: "Olivia Owner", count: 4 }] },
				],
			}),
		});
}
async function setup(api = auditApi(), query = "") {
	await page.viewport(1280, 900);
	return await renderConsole(<Audit />, { api, path: "/org/:orgId/audit", route: `/org/org-1/audit${query}` });
}
const table = () => page.getByRole("table", { name: "Audit events", exact: true });
const drawer = () => page.getByRole("dialog");
const row = (name: string) => table().getByRole("row").filter({ hasText: name });

test("pager labels times and keyboard resizing changes the Time column", async () => {
	await setup();
	await expect.element(page.getByText(/^1–4 of 4 events, 1m to 4m ago$/)).toBeVisible();
	const resize = page.getByRole("separator", { name: "Resize Time", exact: true });
	await expect.element(resize).toHaveAttribute("aria-valuenow", "120");
	resize.element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(resize).toHaveAttribute("aria-valuenow", "136");
});

test("drawer wraps and copies JSON, navigates records and closes its menu before the drawer", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const { router } = await setup();
	await row("Created a resource").first().click();
	await expect.element(drawer().getByRole("heading", { name: "Created a resource", exact: true })).toBeVisible();
	await expect.element(drawer().getByText("Time", { exact: true })).toBeVisible();
	const raw = drawer().element().querySelector("pre")!;
	expect(raw.scrollWidth).toBe(raw.clientWidth);
	const wrap = drawer().getByRole("button", { name: "Wrap lines", exact: true });
	await expect.element(wrap).toHaveAttribute("aria-pressed", "true");
	await wrap.click();
	await expect.element(wrap).toHaveAttribute("aria-pressed", "false");
	await userEvent.keyboard(" ");
	await expect.element(wrap).toHaveAttribute("aria-pressed", "true");
	drawer().getByRole("button", { name: "Copy JSON", exact: true }).element().focus();
	await userEvent.keyboard("{Enter}");
	expect(JSON.parse(copy.mock.lastCall![0])).toMatchObject({ action: "resource.created", requestId: "request-0" });
	await expect.element(drawer().getByRole("button", { name: "Newer", exact: true })).toBeDisabled();
	await drawer().getByRole("button", { name: "More for this event" }).click();
	await expect.element(page.getByRole("menuitem", { name: "More by Olivia Owner", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer()).toBeVisible();
	await drawer().getByRole("button", { name: "Older", exact: true }).click();
	await expect.element(drawer().getByText("request-1", { exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("button", { name: "Newer", exact: true })).toBeEnabled();
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer()).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("event")).toBe(false);
	copy.mockRestore();
});

test("column removal and restoration retain Event ID order and distinct copyable IDs", async () => {
	await setup();
	const headers = () =>
		table()
			.getByRole("columnheader")
			.elements()
			.map((el) => el.textContent.trim());
	expect(headers().slice(0, 5)).toEqual(["Time", "Event ID", "Event", "Target", "Actor"]);
	await page.getByRole("button", { name: "Remove column Event ID", exact: true }).click();
	await page.getByRole("button", { name: "Add column", exact: true }).click();
	await page.getByRole("checkbox", { name: "Event ID", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	expect(headers()[1]).toBe("Event ID");
	const ids = table().getByRole("button", { name: "Copy event ID", exact: true });
	await expect.element(ids).toHaveLength(4);
	const cells = ids.elements().map((button) => page.elementLocator(button.closest("td")!));
	const displayed = cells.map((cell) => cell.element().textContent.trim());
	expect(new Set(displayed).size).toBe(records.length);
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	for (const [i, cell] of cells.entries()) {
		await cell.getByRole("button").click();
		expect(copy).toHaveBeenLastCalledWith(records[i]!.id);
	}
	copy.mockRestore();
	await page.getByRole("button", { name: "Add column", exact: true }).click();
	await page.getByRole("checkbox", { name: "Request ID", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(table().getByRole("columnheader", { name: /^Request ID/ })).toBeVisible();
	await page.getByRole("button", { name: "Remove column Request ID", exact: true }).click();
	await expect.element(table().getByRole("columnheader", { name: /^Request ID/ })).not.toBeInTheDocument();
});

test("denied records expose repeat count and credentials, and changed fields retain masked values", async () => {
	await setup();
	const denied = row("Removed a webhook");
	await expect.element(denied).toMatchTextContent("Denied ×11");
	await expect.element(denied).toMatchTextContent("via CLI");
	await denied.click();
	for (const text of ["needs workspace admin", "203.0.113.7", "loco-cli/1.4"])
		await expect.element(drawer().getByText(text, { exact: true })).toBeVisible();
	await expect
		.element(page.elementLocator(drawer().getByText("Outcome", { exact: true }).element().nextElementSibling!))
		.toHaveTextContent("Denied ×11 needs workspace admin");
	await expect.element(drawer().getByRole("button", { name: /^Changes \(/ })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	const scaled = row("Scaled a resource");
	await expect.element(scaled).toMatchTextContent("via the dashboard");
	expect(scaled.element().querySelector('[data-slot="outcome"]')).toBeNull();
	await scaled.click();
	await expect.element(drawer().getByText("Mozilla/5.0 (fixture)", { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Changes (2)" }).click();
	const changes = drawer().getByRole("list", { name: "Changes", exact: true });
	for (const text of [
		"regions.local-1.replicas.max",
		"1 → 3",
		"WEBHOOK_SECRET_FOR_EXTERNAL_FULFILLMENT_PROVIDER_PRODUCTION_ACCOUNT",
	])
		await expect.element(changes.getByText(text, { exact: true })).toBeVisible();
	await expect.element(changes).toMatchTextContent("[masked]");
});

test("custom and preset ranges send bounds, hide stale rows while pending and disable live for absolute ranges", async () => {
	const api = auditApi();
	const held = api.hold<{ records: typeof records }>();
	api.on(AuditService, {
		listAudit: async (request) => (request.endTime !== undefined ? { records } : await held.response),
	});
	const { router } = await setup(api, `?from=${Date.now() - 86400000}&to=${Date.now()}`);
	await expect.element(table()).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeDisabled();
	const request = api.requests(AuditService, "listAudit").find((r) => !r.includeFacets)!;
	expect(request.startTime!.seconds).toBeLessThan(request.endTime!.seconds);
	await page.getByRole("button", { name: /–/ }).click();
	const range = page.getByRole("dialog", { name: "Time range", exact: true });
	await expect.element(range.getByRole("group", { name: "Presets" }).getByRole("button")).toHaveLength(4);
	await range.getByRole("button", { name: /Past 30 days/ }).click();
	await expect.element(table().getByRole("row").filter({ hasText: "Created a resource" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Older events", exact: true })).toBeDisabled();
	held.release({ records });
	await expect.element(row("Created a resource")).toHaveLength(2);
	expect(new URLSearchParams(router.state.location.search).get("range")).toBe("30d");
	expect(new URLSearchParams(router.state.location.search).has("from")).toBe(false);
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeEnabled();
});

test("event options retain Access ordering and dispatch the chosen type query", async () => {
	const { api, router } = await setup();
	await page.getByRole("button", { name: "Event", exact: true }).click();
	await expect.element(page.getByText(/^0 of \d+$/)).toBeVisible();
	await expect.element(page.getByRole("option").nth(1)).toMatchTextContent("Added someone to a workspace");
	await expect.element(page.getByRole("option", { name: /^Invited someone/ })).toBeVisible();
	await page.getByRole("option", { name: /^Created a resource/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() =>
			api.requests(AuditService, "listAudit").some((r) => !r.includeFacets && r.query === "(@type:resource.created)"),
		)
		.toBe(true);
	expect(new URLSearchParams(router.state.location.search).get("types")).toBe("resource.created");
});

test("suggestions count values, quote actor names and incomplete terms send no history query", async () => {
	const { api } = await setup();
	await expect.element(row("Created a resource")).toHaveLength(2);
	const search = page.getByRole("combobox", { name: "Search and filter" });
	const suggestions = page.getByRole("listbox", { name: "Suggestions" });
	await search.fill("@");
	for (const key of ["actor", "actor_type", "target", "type", "request", "resource", "outcome"])
		await expect.element(suggestions.getByRole("option", { name: new RegExp(`^@${key}\\s*[A-Z]`) })).toHaveLength(1);
	await expect.element(suggestions.getByRole("option")).toHaveLength(7);
	await search.fill("@type:resource.cr");
	await expect
		.element(suggestions.getByRole("option").filter({ hasText: "@type:resource.created" }))
		.toMatchTextContent(/^@type:resource\.created\s*2$/);
	await search.fill("@actor:oliv");
	await suggestions.getByRole("option").filter({ hasText: '@actor:"Olivia Owner"' }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() => api.requests(AuditService, "listAudit").some((r) => r.query === '@actor:"Olivia Owner"'))
		.toBe(true);
	await page.getByRole("button", { name: "Clear", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => api.requests(AuditService, "listAudit").at(-1)?.query).toBe("");
	const count = api.requests(AuditService, "listAudit").length;
	await search.click();
	await userEvent.keyboard("@type:secret.set");
	await new Promise<void>((resolve) =>
		requestAnimationFrame(() =>
			requestAnimationFrame(() => {
				resolve();
			}),
		),
	);
	expect(api.requests(AuditService, "listAudit")).toHaveLength(count);
	await userEvent.keyboard("{Enter}{Escape}");
	await expect.poll(() => api.requests(AuditService, "listAudit").at(-1)?.query).toBe("@type:secret.set");
	expect([
		...new Set(
			api
				.requests(AuditService, "listAudit")
				.slice(count)
				.filter((r) => !r.includeFacets)
				.map((r) => r.query),
		),
	]).toEqual(["@type:secret.set"]);
});

function syntaxError(query: string) {
	const description = query.includes("wrong") ? "unknown field @wrong" : "@type does not compare numbers";
	return new ConnectError(description, Code.InvalidArgument, undefined, [
		{ desc: BadRequestSchema, value: create(BadRequestSchema, { fieldViolations: [{ field: "query", description }] }) },
		{ desc: ErrorInfoSchema, value: create(ErrorInfoSchema, { reason: "QUERY_SYNTAX", metadata: { position: "1" } }) },
	]);
}

test("rejected terms hide the table and remain correctable and readable on a phone and URL remount", async () => {
	const api = auditApi().on(AuditService, {
		listAudit: (request) => {
			if (request.query) throw syntaxError(request.query);
			return { records };
		},
	});
	const { router } = await setup(api, "?q=@type:>1");
	const alert = page.getByRole("alert");
	await expect.element(alert).toMatchTextContent("@type does not compare numbers");
	expect(alert.element().querySelector("mark")?.textContent).toBe("@type:>1");
	await expect.element(table()).not.toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Rows per page" })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Remove type >1", exact: true }).click();
	await expect.element(table()).toBeVisible();
	await page.getByRole("combobox", { name: "Search and filter" }).fill("@wrong:value");
	await userEvent.keyboard("{Enter}{Escape}");
	await expect.element(alert).toMatchTextContent("unknown field @wrong");
	await page.viewport(390, 844);
	await expect.element(alert).toBeVisible();
	await expect.poll(() => document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe("@wrong:value");
	expect(alert.element().querySelector("mark")?.textContent).toBe("@wrong:value");
});

test("invalid link filters explain each removal and retain the valid type and text", async () => {
	const { api, router } = await setup(
		auditApi(),
		"?range=forever&types=resource.created,unknown.event&res=missing&env=missing&size=bad&q=checkout",
	);
	const banner = page.getByRole("status").filter({ hasText: "Some filters in this link couldn’t be used" });
	await expect.element(banner).toBeVisible();
	for (const value of ["forever", "unknown.event", "bad", "missing", "no resource with this name"])
		await expect.element(banner).toMatchTextContent(value);
	await expect
		.poll(() =>
			api
				.requests(AuditService, "listAudit")
				.some((r) => r.query === "(@type:resource.created) checkout" && r.workspaceId === "ws-1"),
		)
		.toBe(true);
	const params = new URLSearchParams(router.state.location.search);
	for (const key of ["range", "res", "env", "size"]) expect(params.has(key)).toBe(false);
	await expect.element(page.getByRole("combobox", { name: "Search and filter" })).toHaveValue("checkout");
	await page.getByRole("button", { name: "Dismiss", exact: true }).click();
	await expect.element(banner).not.toBeInTheDocument();
});

test("structured range errors expose field, RPC and copyable request ID and reset to a working range", async () => {
	const id = "00000000-0000-4000-8000-000000000003";
	const api = auditApi().on(AuditService, {
		listAudit: (request) => {
			if (request.startTime!.seconds < BigInt(Math.floor(Date.now() / 1000) - 8 * 86400))
				throw new ConnectError("Invalid filters", Code.InvalidArgument, { "x-loco-request-id": id }, [
					{
						desc: BadRequestSchema,
						value: create(BadRequestSchema, {
							fieldViolations: [{ field: "start_time", description: "Time range is outside retention." }],
						}),
					},
				]);
			return { records };
		},
	});
	await setup(api, "?range=90d");
	const alert = page.getByRole("alert");
	await expect.element(alert.getByRole("heading")).toHaveTextContent("Couldn’t load events for this time range");
	for (const text of ["start_time", "Time range is outside retention.", "AuditService.ListAudit", "invalid_argument"])
		await expect.element(alert).toMatchTextContent(text);
	await expect.element(table()).not.toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Rows per page" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("combobox", { name: "Search and filter" })).toBeVisible();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await alert.getByTitle("Copy request ID", { exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(id);
	await page.viewport(390, 844);
	await expect.element(alert.getByTitle("Copied", { exact: true })).toBeVisible();
	await expect.poll(() => document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
	await alert.getByRole("button", { name: "Reset to Past 7 days", exact: true }).click();
	await expect.element(table()).toBeVisible();
	await expect.element(alert).not.toBeInTheDocument();
	copy.mockRestore();
});

test("applying the default range sends absolute bounds and disables live", async () => {
	const { api, router } = await setup();
	await page.getByRole("button", { name: /^Past 7 days/ }).click();
	const range = page.getByRole("dialog", { name: "Time range", exact: true });
	await expect.element(range.getByRole("button", { name: /Past 7 days$/ })).toHaveAttribute("aria-pressed", "true");
	await range.getByRole("button", { name: "Apply", exact: true }).click();
	await expect.poll(() => api.requests(AuditService, "listAudit").some((r) => r.endTime !== undefined)).toBe(true);
	const params = new URLSearchParams(router.state.location.search);
	expect(Number(params.get("from"))).toBeLessThan(Number(params.get("to")));
	expect(params.has("range")).toBe(false);
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeDisabled();
});

test("a rejected query restored from a link highlights the same bad term", async () => {
	const api = auditApi().on(AuditService, {
		listAudit: () => {
			throw syntaxError("@wrong:value");
		},
	});
	await setup(api, "?q=@wrong:value");
	await page.viewport(390, 844);
	await expect.element(page.getByRole("alert")).toMatchTextContent("unknown field @wrong");
	expect(page.getByRole("alert").element().querySelector("mark")?.textContent).toBe("@wrong:value");
	await expect.poll(() => document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
});

test("a refused audit stream preserves history and reconnects explicitly", async () => {
	const api = auditApi();
	const held = api.hold<{ records: typeof records; cursor: string }>();
	let refused = true;
	api.on(AuditService, {
		listAudit: () => ({ records, streamCursor: "audit-cursor" }),
		async *streamAudit() {
			if (refused) throw new ConnectError("HTTP 403: Audit stream refused", Code.PermissionDenied);
			yield { records: [], cursor: "audit-cursor" };
			yield await held.response;
		},
	});
	await setup(api, "?live=1");
	const notice = page.getByRole("status").filter({ hasText: "Live updates disconnected" });
	await expect.element(notice).toMatchTextContent("HTTP 403");
	await expect.element(row("Created a resource")).toHaveLength(2);
	const count = api.requests(AuditService, "streamAudit").length;
	refused = false;
	await notice.getByRole("button", { name: "Reconnect", exact: true }).click();
	await expect.poll(() => api.requests(AuditService, "streamAudit").length).toBeGreaterThan(count);
	await expect.element(notice).not.toBeInTheDocument();
	await expect.element(row("Created a resource")).toHaveLength(2);
});
