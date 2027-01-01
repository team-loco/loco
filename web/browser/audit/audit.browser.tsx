import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import { AuditRecordSchema, AuditService } from "@gen/loco/audit/v1/audit_pb";
import { expect, test, vi } from "vitest";
import { holdIntervals } from "../fixture";
import { page, userEvent } from "vitest/browser";
import { dashboardApi, setup as dashboardSetup } from "../dashboard/dashboard-fixture";

const records = ["resource.created", "resource.created", "webhook.deleted", "resource.scaled"].map((action, i) =>
	create(AuditRecordSchema, {
		id: `01a1c8b3-0000-7000-8000-00000000000${i}`,
		seq: BigInt(10 - i),
		action,
		orgId: "org-1",
		workspaceId: "wks-1",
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
	return dashboardApi().on(AuditService, {
		listAudit: () => ({
			records,
			totalCount: records.length,
		}),
	});
}
async function setup(api = auditApi(), query = "") {
	return await dashboardSetup("audit", [1280, 900], api, query);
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
	await row("resource.created").first().click();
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
	await expect.poll(() => new URLSearchParams(router.state.location.search).has("event")).toBe(false);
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
	await page.getByRole("option", { name: "Event ID", exact: true }).click();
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
	await page.getByRole("option", { name: "Request ID", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(table().getByRole("columnheader", { name: /^Request ID/ })).toBeVisible();
	await page.getByRole("button", { name: "Remove column Request ID", exact: true }).click();
	await expect.element(table().getByRole("columnheader", { name: /^Request ID/ })).not.toBeInTheDocument();
});

test("denied records expose repeat count and credentials, and changed fields retain masked values", async () => {
	await setup();
	const denied = row("webhook.deleted");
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
	const scaled = row("resource.scaled");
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
	const request = api.requests(AuditService, "listAudit").at(0)!;
	expect(request.startTime!.seconds).toBeLessThan(request.endTime!.seconds);
	await page.getByRole("button", { name: /–/ }).click();
	const range = page.getByRole("dialog", { name: "Time range", exact: true });
	await range.getByRole("tab", { name: "Relative", exact: true }).click();
	await expect.element(range.getByRole("group", { name: "Presets" }).getByRole("button")).toHaveLength(4);
	await range.getByRole("button", { name: /Past 30 days/ }).click();
	await expect.element(table().getByRole("row").filter({ hasText: "resource.created" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Older events", exact: true })).toBeDisabled();
	held.release({ records });
	await expect.element(row("resource.created")).toHaveLength(2);
	expect(new URLSearchParams(router.state.location.search).get("range")).toBe("30d");
	expect(new URLSearchParams(router.state.location.search).has("from")).toBe(false);
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeEnabled();
});

test("event options retain Access ordering and send the chosen types as actions", async () => {
	const { api, router } = await setup();
	await page.getByRole("button", { name: "Event", exact: true }).click();
	await expect.element(page.getByText(/^0 of \d+$/)).toBeVisible();
	await expect.element(page.getByRole("option").nth(1)).toMatchTextContent("Added someone to a workspace");
	await expect.element(page.getByRole("option", { name: /^Invited someone/ })).toBeVisible();
	await page.getByRole("option", { name: /^Created a resource/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() => api.requests(AuditService, "listAudit").some((r) => r.actions.join() === "resource.created"))
		.toBe(true);
	expect(new URLSearchParams(router.state.location.search).get("types")).toBe("resource.created");
});

test("the actor filter sends a principal ID, or a type for Loco's own records", async () => {
	const { api } = await setup();
	await expect.element(row("resource.created")).toHaveLength(2);
	await page.getByRole("button", { name: "Actor", exact: true }).click();
	await page.getByRole("option", { name: /^Loco System/ }).click();
	await expect
		.poll(() => api.requests(AuditService, "listAudit").some((r) => r.actorType === "system" && r.actorId === ""))
		.toBe(true);
	await page.getByRole("button", { name: /Loco System/ }).click();
	await page.getByRole("option", { name: /^Olivia Owner/ }).click();
	await expect
		.poll(() => api.requests(AuditService, "listAudit").some((r) => r.actorId === "owner" && r.actorType === ""))
		.toBe(true);
});

test("an actor in the link that is not an ID is explained and cleared", async () => {
	const api = auditApi().on(AuditService, {
		listAudit: (request) => {
			if (request.actorId === "Alice")
				throw new ConnectError("Invalid filters", Code.InvalidArgument, undefined, [
					{
						desc: BadRequestSchema,
						value: create(BadRequestSchema, {
							fieldViolations: [{ field: "actor_id", description: "must be a valid UUID" }],
						}),
					},
				]);
			return { records };
		},
	});
	const { router } = await setup(api, "?actor=Alice");
	await expect.element(page.getByRole("alert")).toMatchTextContent("actor_id");
	await expect.element(table()).not.toBeInTheDocument();
	await page.getByRole("alert").getByRole("button", { name: "Clear actor filter", exact: true }).click();
	await expect.element(table()).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).has("actor")).toBe(false);
});

test("request and target filters from a link are sent, shown and cleared", async () => {
	const id = "00000000-0000-4000-8000-000000000042";
	const { api, router } = await setup(auditApi(), `?request=req-9&target=${id}`);
	await expect
		.poll(() => api.requests(AuditService, "listAudit").some((r) => r.requestId === "req-9" && r.targetId === id))
		.toBe(true);
	const request = page.getByRole("button", { name: /^Request / });
	const target = page.getByRole("button", { name: /^Target / });
	await expect.element(request).toHaveAttribute("aria-pressed", "true");
	await request.click();
	await target.click();
	await expect
		.poll(
			() =>
				api.requests(AuditService, "listAudit").at(-1)?.requestId === "" &&
				api.requests(AuditService, "listAudit").at(-1)?.targetId === "",
		)
		.toBe(true);
	const params = new URLSearchParams(router.state.location.search);
	expect(params.has("request") || params.has("target")).toBe(false);
});

test("a target in the link that is not an ID is explained and cleared", async () => {
	const api = auditApi().on(AuditService, {
		listAudit: (request) => {
			if (request.targetId === "web")
				throw new ConnectError("Invalid filters", Code.InvalidArgument, undefined, [
					{
						desc: BadRequestSchema,
						value: create(BadRequestSchema, {
							fieldViolations: [{ field: "target_id", description: "must be a valid UUID" }],
						}),
					},
				]);
			return { records };
		},
	});
	await setup(api, "?target=web");
	await page.getByRole("alert").getByRole("button", { name: "Clear target filter", exact: true }).click();
	await expect.element(table()).toBeVisible();
});

test("invalid link filters explain each removal and retain the valid type", async () => {
	const { api, router } = await setup(
		auditApi(),
		"?range=forever&types=resource.created,unknown.event&res=missing&env=missing&size=bad",
	);
	const banner = page.getByRole("status").filter({ hasText: "Some filters in this link couldn’t be used" });
	await expect.element(banner).toBeVisible();
	for (const value of ["forever", "unknown.event", "bad", "missing", "no resource with this name"])
		await expect.element(banner).toMatchTextContent(value);
	await expect
		.poll(() =>
			api
				.requests(AuditService, "listAudit")
				.some((r) => r.actions.join() === "resource.created" && r.workspaceId === "wks-1"),
		)
		.toBe(true);
	const params = new URLSearchParams(router.state.location.search);
	for (const key of ["range", "res", "env", "size"]) expect(params.has(key)).toBe(false);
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
	await range.getByRole("tab", { name: "Custom", exact: true }).click();
	await range.getByRole("button", { name: "Apply", exact: true }).click();
	await expect.poll(() => api.requests(AuditService, "listAudit").some((r) => r.endTime !== undefined)).toBe(true);
	const params = new URLSearchParams(router.state.location.search);
	expect(Number(params.get("from"))).toBeLessThan(Number(params.get("to")));
	expect(params.has("range")).toBe(false);
	await expect.element(page.getByRole("button", { name: "Live", exact: true })).toBeDisabled();
});

test("a refused check for new records keeps the history and Reconnect checks again", async () => {
	const api = auditApi();
	let refused = true;
	api.on(AuditService, {
		listAudit: ({ followCursor }) => {
			if (followCursor === "") return { records, followCursor: "audit-cursor" };
			if (refused) throw new ConnectError("HTTP 403: Audit check refused", Code.PermissionDenied);
			return { followCursor: "audit-cursor-2" };
		},
	});
	await setup(api, "?live=1");
	const notice = page.getByRole("status").filter({ hasText: "Live updates disconnected" });
	await expect.element(notice).toMatchTextContent("HTTP 403");
	await expect.element(row("resource.created")).toHaveLength(2);
	refused = false;
	await notice.getByRole("button", { name: "Reconnect", exact: true }).click();
	await expect.element(notice).not.toBeInTheDocument();
	await expect.element(row("resource.created")).toHaveLength(2);
});

test("a live audit log checks with its filters and lists again only when a record is new", async () => {
	holdIntervals();
	let saved: typeof records = [];
	const api = auditApi().on(AuditService, {
		listAudit: ({ followCursor }) =>
			followCursor === ""
				? { records: [...saved, ...records], followCursor: "audit-cursor" }
				: { records: saved, followCursor: "audit-cursor-2" },
	});
	await setup(api, "?live=1&types=resource.created");
	const checks = () => api.requests(AuditService, "listAudit").filter((r) => r.followCursor !== "");
	const lists = () => api.requests(AuditService, "listAudit").filter((r) => r.followCursor === "");
	await expect.poll(() => checks().length).toBe(1);
	expect(checks()[0]).toMatchObject({
		followCursor: "audit-cursor",
		actions: ["resource.created"],
	});
	const listed = lists().length;
	await vi.advanceTimersByTimeAsync(5_000);
	await expect.poll(() => checks().length).toBe(2);
	expect(checks()[1]!.followCursor).toBe("audit-cursor-2");
	expect(lists()).toHaveLength(listed);
	saved = [{ ...records[0]!, id: "record-new", seq: 1000n }];
	await vi.advanceTimersByTimeAsync(5_000);
	await expect.element(row("resource.created")).toHaveLength(3);
});
