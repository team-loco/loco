import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WebhookFormat, WebhookSchema, WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { ContextProvider } from "@/context/ContextProvider";
import { Toaster } from "@/components/design/Sonner";
import { TooltipProvider } from "@/components/design/Tooltip";
import { ThemeContext } from "@/lib/theme-context";
import { toast } from "@/lib/toast";
import { SystemWebhooks } from "@/pages/system/Webhooks";
import { Webhooks } from "@/pages/Webhooks";
import { FakeApi, renderApp, staticTheme } from "../fixture";

const base = "/org/org-1/wks/ws-1/webhooks";
const url = "https://hooks.invalid/loco";
const secret = "whsec_synthetic-browser-secret";
const drawer = () => page.getByRole("dialog", { name: "hooks.invalid", exact: true });
const deliveries = () => drawer().getByRole("list", { name: "Deliveries", exact: true });
const hook = () =>
	create(WebhookSchema, {
		id: "hook-1",
		url,
		eventTypes: ["resource.created"],
		createdAt: timestampFromMs(Date.now()),
	});
const failure = () => new ConnectError("", Code.Unavailable);

const CHAT_HINT = "Loco will auto-format each event for Discord and Slack webhooks.";

function fixture(empty = false, installation = false) {
	const state = { hooks: empty ? [] : [hook()], failReads: false, failSave: false };
	const response = (offset = 0, size = 25) => ({
		deliveries: Array.from({ length: Math.min(size, 31 - offset) }, (_, i) => ({
			id: `delivery-${offset + i}`,
			eventType: "resource.created",
			status: "failed",
			attempts: 1,
			lastError: "fixture receiver unavailable",
			createdAt: timestampFromMs(Date.now() - (offset + i + 1) * 60_000),
		})),
		nextPageToken: offset + size < 31 ? "next" : "",
		totalCount: 31,
		allCount: 31,
		failingCount: 31,
	});
	const api = new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(WorkspaceService, { getWorkspace: () => ({ workspace: { id: "ws-1", name: "shared", orgId: "org-1" } }) })
		.on(OrgService, { getOrgLimits: () => ({ limits: { limits: { webhooksPerWorkspace: 10 } } }) })
		.on(WebhookService, {
			listWebhooks: () => ({ webhooks: state.hooks }),
			listWebhookDeliveries: (req) => {
				if (req.installation !== installation) throw new ConnectError("wrong webhook scope", Code.InvalidArgument);
				if (state.failReads) throw failure();
				return response(req.pageToken === "" ? 0 : 25, req.pageSize || 25);
			},
			sendTestEvent: () => ({}),
			redeliverWebhookDelivery: () => ({}),
			updateWebhook: (req) => {
				if (state.failSave) throw failure();
				state.hooks = state.hooks.map((h) =>
					create(WebhookSchema, { ...h, name: req.name, url: req.url, eventTypes: req.eventTypes }),
				);
				return {};
			},
			createWebhook: (req) => {
				state.hooks.push(
					create(WebhookSchema, { id: "named-hook", name: req.name, url: req.url, eventTypes: req.eventTypes }),
				);
				return { secret };
			},
			rotateWebhookSecret: () => ({ secret }),
		});
	return { api, state, response };
}

async function setup(f = fixture(), query = "", system = false) {
	await page.viewport(1280, 900);
	onTestFinished(() => {
		toast.dismiss();
		vi.restoreAllMocks();
	});
	return {
		...f,
		...(await renderApp(
			<ContextProvider>
				<ThemeContext value={staticTheme}>
					<TooltipProvider>
						{system ? <SystemWebhooks /> : <Webhooks />}
						<Toaster />
					</TooltipProvider>
				</ThemeContext>
			</ContextProvider>,
			{
				api: f.api,
				route: (system ? "/system/webhooks" : base) + query,
				path: system ? "/system/webhooks" : "/org/:orgId/wks/:workspaceId/webhooks",
			},
		)),
	};
}

async function openDrawer() {
	await page.getByRole("button", { name: `Deliveries for ${url}`, exact: true }).click();
	await expect.element(drawer()).toBeVisible();
}

async function action(name: string) {
	await drawer()
		.getByRole("button", { name: `Actions for ${url}` })
		.click();
	await page.getByRole("menuitem", { name, exact: true }).click();
}

test("the empty workspace links to docs and opens and cancels its first webhook", async () => {
	await setup(fixture(true));
	const hero = page.getByRole("heading", { name: "No webhooks yet", exact: true });
	await expect.element(hero).toBeVisible();
	await expect
		.poll(() => page.getByRole("link", { name: "Docs", exact: true }).element().getAttribute("href"))
		.toMatch(/\/operations\/webhooks\/$/);
	await page.getByRole("button", { name: "New webhook", exact: true }).last().click();
	const dialog = page.getByRole("dialog", { name: "New webhook in shared", exact: true });
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
});

test("search, drawer links and clipboard identify the selected webhook and restore its URL", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const { router, unmount } = await setup();
	const search = page.getByRole("textbox", { name: "Search webhooks", exact: true });
	await search.fill("no-match");
	await expect.element(page.getByText("No webhooks match.", { exact: true })).toBeVisible();
	await search.fill("resource.created");
	await expect.element(page.getByRole("img", { name: /recent deliveries/ })).toBeVisible();
	await openDrawer();
	await expect.poll(() => router.state.location.search).toContain("hook=hook-1");
	const shared = router.state.location.search;
	await unmount();
	await setup(fixture(), shared);
	await expect.element(drawer()).toBeVisible();
	await expect.element(drawer().getByText(url, { exact: true })).toBeVisible();
	for (const [name, value] of [
		["Copy URL", url],
		["hook-1", "hook-1"],
	] as const) {
		await drawer().getByRole("button", { name, exact: true }).click();
		expect(copy).toHaveBeenLastCalledWith(value);
	}
});

test("drawer counts the deliveries it lists after the webhook's row counted earlier ones", async () => {
	const f = fixture();
	let sent = 1;
	let status = "pending";
	const deliveriesNow = () => ({
		deliveries: Array.from({ length: sent }, (_, i) => ({
			id: `delivery-${i}`,
			eventType: "webhook.created",
			status,
			attempts: 1,
			createdAt: timestampFromMs(Date.now() - (i + 1) * 60_000),
		})),
		totalCount: sent,
		allCount: sent,
		failingCount: status === "failed" ? sent : 0,
	});
	f.api.on(WebhookService, { listWebhookDeliveries: () => deliveriesNow() });
	await setup(f);
	await expect.element(page.getByRole("img", { name: /^1 recent deliveries/ })).toBeVisible();
	sent = 2;
	status = "failed";
	await openDrawer();
	await expect.element(deliveries().getByRole("listitem")).toHaveLength(2);
	await expect.element(drawer().getByText("1–2 of 2", { exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("button", { name: /^All\s*2$/ })).toBeVisible();
	await expect.element(drawer().getByRole("button", { name: /^Failing\s*2$/ })).toBeVisible();
});

test("webhook row counts a delivery that fails after the row loaded", async () => {
	const f = fixture();
	let status = "pending";
	f.api.on(WebhookService, {
		listWebhookDeliveries: () => ({
			deliveries: [
				{ id: "delivery-0", eventType: "webhook.created", status, attempts: 1, createdAt: timestampFromMs(Date.now()) },
			],
			totalCount: 1,
			allCount: 1,
			failingCount: status === "failed" ? 1 : 0,
		}),
	});
	await setup(f);
	await expect.element(page.getByRole("img", { name: "1 recent deliveries, 0 failing in total" })).toBeVisible();
	status = "failed";
	await expect
		.element(page.getByRole("img", { name: "1 recent deliveries, 1 failing in total" }), { timeout: 10_000 })
		.toBeVisible();
});

test("webhook row shows a failed delivery and its failing count in the same render", async () => {
	const f = fixture();
	let status = "pending";
	f.api.on(WebhookService, {
		// Counting answers later than listing, as a large count does.
		listWebhookDeliveries: async (req) => {
			const counted = status === "failed" ? 1 : 0;
			if (req.includeTotalCount) await new Promise((done) => setTimeout(done, 300));
			return {
				deliveries: [
					{ id: "delivery-0", eventType: "webhook.created", status, attempts: 1, createdAt: timestampFromMs(0) },
				],
				totalCount: 1,
				allCount: 1,
				failingCount: counted,
			};
		},
	});
	await setup(f);
	const strip = page.getByRole("img", { name: /^1 recent deliveries/ });
	await expect.element(strip).toBeVisible();
	status = "failed";
	const tick = () => strip.element().querySelector("i")?.getAttribute("title") ?? "";
	await expect.poll(tick, { timeout: 10_000, interval: 5 }).toMatch(/failed/i);
	expect(strip.element().getAttribute("aria-label")).toBe("1 recent deliveries, 1 failing in total");
});

test("drawer shows the format the API picked for the webhook's URL", async () => {
	const f = fixture();
	f.state.hooks[0]!.format = WebhookFormat.SLACK;
	await setup(f);
	await openDrawer();
	await expect.element(drawer().getByText("Slack message", { exact: true })).toBeVisible();
});

test("the create form says Loco auto-formats events for a Slack or Discord URL as it is typed", async () => {
	await setup(fixture(), "?new=1");
	const creation = page.getByRole("dialog", { name: "New webhook in shared", exact: true });
	const endpoint = creation.getByRole("textbox", { name: "Endpoint URL", exact: true });
	await endpoint.fill("https://hooks.slack.com/services/T000/B000/XXXX");
	await expect.element(endpoint).toHaveAccessibleDescription(CHAT_HINT);
	await endpoint.fill("https://discord.com/api/webhooks/123456/token");
	await expect.element(endpoint).toHaveAccessibleDescription(CHAT_HINT);
	await endpoint.fill("https://hooks.example.com/loco");
	await expect.element(creation.getByText(CHAT_HINT)).not.toBeInTheDocument();
	await endpoint.fill("https://hooks.slack.com/services/T0");
	await expect.element(endpoint).toHaveAccessibleDescription(CHAT_HINT);
});

test("editing a saved Slack webhook shows the chat hint on first paint", async () => {
	const f = fixture();
	f.state.hooks[0]!.url = "https://hooks.slack.com/services/T000/B000/XXXX";
	await setup(f);
	await page.getByRole("button", { name: "Deliveries for https://hooks.slack.com/services/T000/B000/XXXX" }).click();
	await page.getByRole("button", { name: "Actions for https://hooks.slack.com/services/T000/B000/XXXX" }).click();
	await page.getByRole("menuitem", { name: "Edit", exact: true }).click();
	const edit = page.getByRole("dialog", { name: "Edit webhook", exact: true });
	await expect
		.element(edit.getByRole("textbox", { name: "Endpoint URL", exact: true }))
		.toHaveAccessibleDescription(CHAT_HINT);
});

test("drawer groups selected events by type and preserves full event names", async () => {
	const f = fixture();
	f.state.hooks[0]!.eventTypes = [
		"domain.created",
		"resource.created",
		"resource.partial_transferred",
		"domain.deleted",
		"build.failed",
		"webhook.test",
		"invitation.created",
	];
	await setup(f);
	await openDrawer();
	for (const [group, types] of [
		["Resources", ["resource.created", "resource.partial_transferred"]],
		["Domains", ["domain.created", "domain.deleted"]],
		["Builds", ["build.failed"]],
		["Workspace", ["webhook.test"]],
		["Organizations", ["invitation.created"]],
	] as const) {
		const list = drawer().getByRole("list", { name: `${group} events`, exact: true });
		await expect.element(list.getByRole("listitem")).toHaveLength(types.length);
		for (const type of types) await expect.element(list.getByText(type, { exact: true })).toBeVisible();
	}
	await expect.element(drawer().getByRole("list", { name: "Deployments events", exact: true })).not.toBeInTheDocument();
	await page.viewport(320, 844);
	await expect.element(drawer().getByText("resource.partial_transferred", { exact: true })).toBeVisible();
	const body = drawer().element().querySelector<HTMLElement>('[data-slot="sheet-body"]')!;
	expect(body.scrollWidth).toBeLessThanOrEqual(body.clientWidth);
	const chip = drawer().getByText("resource.partial_transferred", { exact: true }).element();
	expect(chip.scrollWidth).toBeLessThanOrEqual(chip.clientWidth);
	expect(chip.getBoundingClientRect().right).toBeLessThanOrEqual(body.getBoundingClientRect().right);
});

test("paging and page size preserve keyboard focus while loading and request the chosen page", async () => {
	const f = fixture();
	const held = f.api.hold<ReturnType<typeof f.response>>();
	f.api.on(WebhookService, {
		listWebhookDeliveries: async (req) => {
			if (req.pageToken !== "") return await held.response;
			return f.response(0, req.pageSize || 25);
		},
	});
	const { api } = await setup(f);
	await openDrawer();
	await expect.element(deliveries().getByRole("listitem")).toHaveLength(25);
	const next = drawer().getByRole("button", { name: "Next page", exact: true });
	next.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect
		.poll(() => api.requests(WebhookService, "listWebhookDeliveries").some((req) => req.pageToken === "next"))
		.toBe(true);
	await expect.element(next).toHaveFocus();
	held.release(f.response(25, 25));
	await expect.element(drawer().getByText("26–31 of 31", { exact: true })).toBeVisible();
	await expect.element(deliveries().getByRole("listitem")).toHaveLength(6);
	await drawer().getByRole("button", { name: "50", exact: true }).click();
	await expect.element(drawer().getByText("1–31 of 31", { exact: true })).toBeVisible();
	expect(api.requests(WebhookService, "listWebhookDeliveries").some((req) => req.pageSize === 50)).toBe(true);
});

test("failed refresh retains deliveries and send/retry/redeliver preserve focus and recover", async () => {
	const f = fixture();
	const sent = f.api.hold<Record<string, never>>();
	const redelivery = f.api.hold<Record<string, never>>();
	const retryRead = f.api.hold<ReturnType<typeof f.response>>();
	let retrying = false;
	f.api.on(WebhookService, {
		sendTestEvent: async () => await sent.response,
		redeliverWebhookDelivery: async () => await redelivery.response,
		listWebhookDeliveries: async (req) => {
			if (retrying) return await retryRead.response;
			if (f.state.failReads) throw failure();
			return f.response(0, req.pageSize || 25);
		},
	});
	const { api } = await setup(f);
	await openDrawer();
	await expect.element(deliveries().getByRole("listitem")).toHaveLength(25);
	f.state.failReads = true;
	const send = drawer().getByRole("button", { name: "Send test event", exact: true });
	send.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => api.requests(WebhookService, "sendTestEvent")).toHaveLength(1);
	await expect.element(send).toHaveFocus();
	sent.release({});
	await expect.element(page.getByText("Sent a test event", { exact: true })).toBeVisible();
	await expect.element(send).toHaveFocus();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent("Couldn’t refresh deliveries");
	await expect.element(deliveries().getByRole("listitem")).toHaveLength(25);
	const retry = drawer()
		.getByRole("alert")
		.getByRole("button", { name: /^Retry/ });
	const box = retry.element().getBoundingClientRect();
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: { x: box.x + 10, y: box.y + box.height / 2 } }]);
	await page.getByText("Sent a test event", { exact: true }).hover();
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.element(drawer()).toHaveAttribute("data-open", "");
	retry.element().focus();
	const failedReads = api.requests(WebhookService, "listWebhookDeliveries").length;
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => api.requests(WebhookService, "listWebhookDeliveries").length).toBeGreaterThan(failedReads);
	await expect.element(drawer().getByRole("alert")).toMatchTextContent("Couldn’t refresh deliveries");
	await expect.element(retry).toHaveFocus();
	retrying = true;
	f.state.failReads = false;
	const reads = api.requests(WebhookService, "listWebhookDeliveries").length;
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => api.requests(WebhookService, "listWebhookDeliveries").length).toBeGreaterThan(reads);
	await expect.element(retry).toHaveFocus();
	retrying = false;
	retryRead.release(f.response());
	await expect.element(drawer().getByRole("alert")).not.toBeInTheDocument();
	const redeliver = deliveries().getByRole("button", { name: "Redeliver resource.created", exact: true }).first();
	redeliver.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => api.requests(WebhookService, "redeliverWebhookDelivery")).toHaveLength(1);
	await expect.element(redeliver).toHaveFocus();
	redelivery.release({});
	await expect.element(page.getByText("Redelivering resource.created", { exact: true })).toBeVisible();
});

test("editing validates HTTPS and keeps Save focused after a failed save before retrying", async () => {
	const { api, state } = await setup();
	await openDrawer();
	await action("Edit");
	const edit = page.getByRole("dialog", { name: "Edit webhook", exact: true });
	const endpoint = edit.getByRole("textbox", { name: "Endpoint URL", exact: true });
	await expect.element(endpoint).toHaveValue(url);
	await endpoint.fill("http://hooks.invalid/loco");
	await expect.element(endpoint).toHaveAttribute("aria-invalid", "true");
	await expect.element(edit.getByText("Use an https:// URL.", { exact: true })).toBeVisible();
	const save = edit.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	await endpoint.fill("https://hooks.invalid/updated");
	await edit.getByRole("button", { name: "All events", exact: true }).click();
	state.failSave = true;
	await save.click();
	await expect.element(edit.getByText("Could not save the webhook.", { exact: true })).toBeVisible();
	await expect.element(save).toHaveFocus();
	state.failSave = false;
	await save.click();
	await expect.element(edit).not.toBeInTheDocument();
	expect(api.requests(WebhookService, "updateWebhook").at(-1)).toMatchObject({
		workspaceId: "ws-1",
		webhookId: "hook-1",
		url: "https://hooks.invalid/updated",
		eventTypes: [],
	});
});

test("rotation submits the grace period, masks the secret and requires explicit dismissal", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const { api } = await setup();
	await openDrawer();
	await action("Rotate signing secret");
	const rotation = page.getByRole("dialog", { name: "Rotate signing secret", exact: true });
	await rotation.getByRole("button", { name: "1 hour", exact: true }).click();
	await rotation.getByRole("button", { name: "Rotate", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "New signing secret", exact: true });
	await expect.element(dialog.getByText(/Copy it now\./)).toBeVisible();
	const value = () => dialog.element().querySelector("[data-secret-value]")!.textContent;
	expect(value()).toMatch(/^•+$/);
	await dialog.getByRole("button", { name: "Show signing secret", exact: true }).click();
	expect(value()).toBe(secret);
	await dialog.getByRole("button", { name: "Hide signing secret", exact: true }).click();
	expect(value()).toMatch(/^•+$/);
	expect(dialog.element().innerHTML).not.toContain(secret);
	await dialog.getByRole("button", { name: "Copy signing secret", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(secret);
	await userEvent.pointer([{ keys: "[MouseLeft]", coords: { x: 5, y: 5 } }]);
	await expect.element(dialog).toBeVisible();
	await dialog.getByRole("button", { name: "Done", exact: true }).click();
	expect(api.requests(WebhookService, "rotateWebhookSecret")).toMatchObject([{ gracePeriodSeconds: 3600 }]);
});

test("prefilled events, labels and private-address validation lead to a named webhook and one-time secret", async () => {
	const f = fixture();
	f.state.hooks[0]!.url = "https://hooks.invalid/updated";
	const { api } = await setup(f, "?new=1&types=build.failed");
	const creation = page.getByRole("dialog", { name: "New webhook in shared", exact: true });
	await expect
		.element(creation.getByRole("button", { name: "Choose events", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	const builds = creation.getByRole("checkbox", { name: /^Builds / });
	await expect.element(builds).toHaveAttribute("aria-checked", "mixed");
	await expect.element(builds).toHaveAccessibleName(/^Builds 1 of \d+$/);
	await expect
		.element(creation.getByRole("button", { name: "Hide builds events", exact: true }))
		.toHaveAttribute("aria-expanded", "true");
	await expect.element(creation.getByRole("checkbox", { name: "build.failed", exact: true })).toBeChecked();
	await expect.element(creation.getByText(/^1 of \d+ events$/)).toBeVisible();
	const name = creation.getByRole("textbox", { name: "Name (optional)", exact: true });
	await expect.element(name).toHaveFocus();
	await expect.element(name).toHaveAccessibleDescription("Shown in the webhook list.");
	await expect.element(creation.getByRole("textbox").first()).toHaveAccessibleName("Name (optional)");
	const endpoint = creation.getByRole("textbox", { name: "Endpoint URL", exact: true });
	await endpoint.fill("https://127.0.0.1/hook");
	await expect
		.element(creation.getByText("Private and reserved addresses are blocked.", { exact: true }))
		.toBeVisible();
	await expect.element(creation.getByRole("button", { name: "Create webhook", exact: true })).toBeDisabled();
	await endpoint.fill("https://hooks.invalid/named");
	await name.fill("Billing alerts");
	await creation.getByRole("button", { name: "Show deployments events", exact: true }).click();
	for (const outcome of ["ready", "failed"])
		await expect.element(creation.getByRole("checkbox", { name: `deployment.${outcome}`, exact: true })).toBeVisible();
	await creation.getByRole("button", { name: "Create webhook", exact: true }).click();
	const signing = page.getByRole("dialog", { name: "Signing secret", exact: true });
	await expect.element(signing).toBeVisible();
	await userEvent.pointer([{ keys: "[MouseLeft]", coords: { x: 5, y: 5 } }]);
	await expect.element(signing).toBeVisible();
	await expect.element(signing.getByRole("button", { name: "Close", exact: true })).not.toBeInTheDocument();
	await signing.getByRole("button", { name: "Done", exact: true }).click();
	const named = page.getByRole("button", { name: "Deliveries for https://hooks.invalid/named", exact: true });
	await expect.element(named).toMatchTextContent("Billing alerts");
	await expect.element(named).toMatchTextContent("hooks.invalid/named");
	await expect
		.element(page.getByRole("button", { name: "Deliveries for https://hooks.invalid/updated", exact: true }))
		.toMatchTextContent("hooks.invalid");
	await named.hover();
	await expect
		.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent)
		.toBe("https://hooks.invalid/named");
	await page.getByRole("textbox", { name: "Search webhooks", exact: true }).fill("billing");
	await expect.element(named).toBeVisible();
	await expect.element(page.getByRole("row")).toHaveLength(2);
	await named.click();
	await expect.element(page.getByRole("dialog", { name: "Billing alerts", exact: true })).toBeVisible();
	expect(api.requests(WebhookService, "createWebhook")).toMatchObject([
		{ name: "Billing alerts", url: "https://hooks.invalid/named", eventTypes: ["build.failed"] },
	]);
});

test("slash focuses page search and allows immediate typing", async () => {
	await setup();
	const search = page.getByRole("textbox", {
		name: "Search webhooks",
		exact: true,
	});
	await expect.element(search).toBeVisible();
	if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
	await userEvent.keyboard("/checkout");
	await expect.element(search).toHaveFocus();
	await expect.element(search).toHaveValue("checkout");
	await userEvent.keyboard("/");
	await expect.element(search).toHaveValue("checkout/");
});

test("system admins create installation webhooks and see the signing secret once", async () => {
	const { api } = await setup(fixture(true, true), "", true);
	await page.getByRole("button", { name: "New webhook", exact: true }).first().click();
	const dialog = page.getByRole("dialog");
	await expect.element(dialog).toMatchTextContent("New installation webhook");
	const endpoint = dialog.getByRole("textbox", { name: "Endpoint URL", exact: true });
	await endpoint.fill("https://hooks.slack.com/services/T000/B000/XXXX");
	await expect.element(endpoint).toHaveAccessibleDescription(CHAT_HINT);
	await endpoint.fill("http://notifier.internal/events");
	await expect.element(dialog.getByText(CHAT_HINT)).not.toBeInTheDocument();
	await dialog.getByRole("button", { name: "Choose events", exact: true }).click();
	await dialog.getByRole("button", { name: "Show installation alerts events" }).click();
	await dialog.getByRole("checkbox", { name: "alert.firing", exact: true }).click();
	await dialog.getByRole("button", { name: "Create webhook", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: "Signing secret", exact: true })).toBeVisible();
	expect(api.requests(WebhookService, "createWebhook").at(-1)).toMatchObject({
		installation: true,
		workspaceId: "",
		url: "http://notifier.internal/events",
		eventTypes: ["alert.firing"],
	});
	expect(api.requests(WebhookService, "listWebhooks").at(-1)).toMatchObject({ installation: true, workspaceId: "" });
	await page.getByRole("button", { name: "Done", exact: true }).click();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
});

test("system readers cannot read installation webhook configuration", async () => {
	const f = fixture();
	f.api.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.READ }] }) });
	const view = await setup(f, "", true);
	await expect.poll(() => view.router.state.location.pathname).toBe("/system");
	expect(f.api.requests(WebhookService, "listWebhooks")).toHaveLength(0);
});

test("installation webhook rows load recent delivery status with the installation target", async () => {
	const { api } = await setup(fixture(false, true), "", true);
	await expect
		.element(page.getByRole("img", { name: "24 recent deliveries, 31 failing in total", exact: true }))
		.toBeVisible();
	expect(
		api.requests(WebhookService, "listWebhookDeliveries").every((req) => req.installation && req.workspaceId === ""),
	).toBe(true);
});

test("retrying the workspace load keeps the error and its Retry button until the request settles", async () => {
	const f = fixture();
	const failedRetry = f.api.hold<Record<string, never>>();
	const recoveredRetry = f.api.hold<{ workspace: { id: string; name: string; orgId: string } }>();
	let reads = 0;
	f.api.on(WorkspaceService, {
		getWorkspace: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("store is down", Code.Internal);
			if (reads === 2) return await failedRetry.response;
			return await recoveredRetry.response;
		},
	});
	await setup(f);
	const error = page.getByRole("alert");
	const retry = page.getByRole("button", { name: "Retry", exact: true });
	const retrying = page.getByRole("button", { name: /Retrying$/ });
	await expect.element(error).toMatchTextContent("Couldn’t load webhooks");
	await retry.click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load webhooks");
	failedRetry.fail(new ConnectError("store is down", Code.Internal));
	await expect.element(retry).toBeEnabled();
	await retry.click();
	await expect.poll(() => reads).toBe(3);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load webhooks");
	recoveredRetry.release({ workspace: { id: "ws-1", name: "shared", orgId: "org-1" } });
	await expect.element(page.getByRole("button", { name: `Deliveries for ${url}`, exact: true })).toBeVisible();
	await expect.element(error).not.toBeInTheDocument();
});

const loaders = () => document.querySelectorAll('[data-slot="list-loader"]');
const emptyHero = () => page.getByRole("heading", { name: "No webhooks yet", exact: true });
const newWebhook = () => page.getByRole("button", { name: "New webhook", exact: true }).first();

test("a list still loading shows the real header, one placeholder and no empty state; a fast answer never reveals it", async () => {
	const f = fixture(true);
	const held = f.api.hold<{ webhooks: never[] }>();
	f.api.on(WebhookService, { listWebhooks: async () => await held.response });
	await setup(f);
	await expect.element(page.getByRole("heading", { name: "Webhooks", exact: true })).toBeVisible();
	await expect.poll(() => loaders().length).toBe(1);
	// The placeholder is laid out at once and stays transparent for 300 ms, so an answer before then shows none.
	const style = getComputedStyle(loaders()[0]!);
	expect(style.animationName).toBe("skeleton-in");
	expect(style.animationDelay).toBe("0.3s");
	await expect.element(emptyHero()).not.toBeInTheDocument();
	held.release({ webhooks: [] });
	await expect.element(emptyHero()).toBeVisible();
	expect(loaders()).toHaveLength(0);
});

test("the create action is shown and disabled while the permissions or the limit are unknown", async () => {
	const f = fixture();
	const limits = f.api.hold<{ limits: { limits: { webhooksPerWorkspace: number } } }>();
	f.api.on(OrgService, { getOrgLimits: async () => await limits.response });
	await setup(f);
	await expect.element(page.getByRole("button", { name: `Deliveries for ${url}`, exact: true })).toBeVisible();
	await expect.element(newWebhook()).toBeDisabled();
	limits.release({ limits: { limits: { webhooksPerWorkspace: 10 } } });
	await expect.element(newWebhook()).toBeEnabled();
});

test("a table with rows stays on screen while its list reloads", async () => {
	const f = fixture();
	const { queryClient } = await setup(f);
	const row = page.getByRole("button", { name: `Deliveries for ${url}`, exact: true });
	await expect.element(row).toBeVisible();
	const held = f.api.hold<{ webhooks: never[] }>();
	f.api.on(WebhookService, { listWebhooks: async () => await held.response });
	void queryClient.invalidateQueries();
	await expect.poll(() => f.api.requests(WebhookService, "listWebhooks").length).toBe(2);
	await expect.element(row).toBeVisible();
	expect(loaders()).toHaveLength(0);
});
