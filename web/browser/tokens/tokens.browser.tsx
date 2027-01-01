import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenSchema, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Tokens } from "@/pages/Tokens";
import { FakeApi, renderConsole } from "../fixture";

const credential = "loco_synthetic_browser_credential";
const workspaces = [
	{ id: "ws-shared", orgId: "org-acme", name: "shared", resourceCount: 1 },
	{ id: "ws-sibling", orgId: "org-acme", name: "sibling", resourceCount: 1 },
];
const resources = [
	{ id: "res-store", name: "storefront-web", workspaceId: "ws-shared", workspaceName: "shared" },
	{ id: "res-inventory", name: "inventory-api", workspaceId: "ws-sibling", workspaceName: "sibling" },
];
function tokenApi(inherited = false) {
	const token = create(TokenSchema, {
		name: inherited ? "inherits" : "ci-source",
		entityType: EntityType.ORGANIZATION,
		entityId: "org-acme",
		expiresAt: timestampFromMs(Date.now() + 3_600_000),
		scopes: [
			{
				entityType: inherited ? EntityType.RESOURCE : EntityType.ORGANIZATION,
				entityId: inherited ? "res-inventory" : "org-acme",
				scope: Scope.READ,
			},
		],
	});
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "owner", name: "Olivia Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].flatMap((scope) => [
					{ entityType: EntityType.ORGANIZATION, entityId: "org-acme", scope },
					{ entityType: EntityType.USER, entityId: "owner", scope },
				]),
			}),
			listTokens: (request) => ({ tokens: request.entityType === EntityType.ORGANIZATION ? [token] : [] }),
			createToken: () => ({ token: credential }),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-acme", name: "acme" }] }),
			getOrgLimits: () => ({ limits: { limits: { tokensPerEntity: 100 } } }),
			listOrgMembers: () => ({ members: [] }),
		})
		.on(ConfigService, {
			getConfig: () => ({ apiTokenMaxLifetimeSeconds: 86400n * 365n, countLimits: { tokensPerEntity: 100 } }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: workspaces[0] }),
			listOrgWorkspaces: (request) => ({
				workspaces: workspaces.filter((ws) => ws.name.includes(request.query)),
				totalCount: 2,
			}),
		})
		.on(ResourceService, {
			listOrgResources: (request) => ({
				resources: resources.filter((resource) =>
					request.resourceIds.length
						? request.resourceIds.includes(resource.id)
						: resource.name.includes(request.query),
				),
				totalCount: 2,
			}),
			listWorkspaceResources: (request) => ({
				resources: resources.filter(
					(resource) => resource.workspaceId === request.workspaceId && resource.name.includes(request.query),
				),
				totalCount: 1,
			}),
		});
}
async function setup(api = tokenApi()) {
	localStorage.setItem("loco:active-org:v1", "org-acme");
	localStorage.setItem("loco:active-workspace:v1", "ws-shared");
	return await renderConsole(<Tokens />, { api, route: "/tokens?owner=org" });
}
const drawer = () => page.getByRole("dialog", { name: "New token", exact: true });

test("owner selection and immutable token details open from the keyboard without edit controls", async () => {
	await setup();
	await expect
		.element(page.getByRole("group", { name: "Owner", exact: true }).getByRole("button", { name: /^Organization/ }))
		.toHaveAttribute("aria-pressed", "true");
	const count = page
		.getByRole("group", { name: "Owner", exact: true })
		.getByRole("button", { name: /^Organization/ })
		.getByText("1", { exact: true });
	await expect.element(count).toHaveTextContent("1");
	const row = page.getByRole("row", { name: "View access for ci-source" });
	row.element().focus();
	await userEvent.keyboard("{Enter}");
	const details = page.getByRole("dialog", { name: "Token details", exact: true });
	await expect.element(details.getByLabelText("Name", { exact: true })).toHaveValue("ci-source");
	for (const name of ["Name", "Owner", "Expires"])
		await expect.element(details.getByLabelText(name, { exact: true })).toHaveAttribute("readonly", "");
	await expect.element(details.getByRole("button", { name: "Create token", exact: true })).not.toBeInTheDocument();
	await expect.element(details.getByLabelText("Add a workspace or resource", { exact: true })).not.toBeInTheDocument();
	for (const text of ["acme", "Read"]) await expect.element(details.getByText(text, { exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(details).not.toBeInTheDocument();
});

test("duplicate names validate and preview their slug, and token and curl secrets reveal and copy independently on a phone", async () => {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const { api } = await setup();
	await page.getByRole("button", { name: "Actions for ci-source" }).click();
	await page.getByRole("menuitem", { name: "Duplicate" }).click();
	const name = drawer().getByLabelText("Name", { exact: true });
	await expect.element(name).toHaveValue("ci-source-copy");
	await name.fill("");
	await userEvent.keyboard("{Enter}");
	await expect.element(drawer().getByText("Enter a name.", { exact: true })).toBeVisible();
	await name.fill("QA Token <script>");
	await expect.element(name).toHaveValue("QA Token <script>");
	await expect.element(drawer().getByText("Saved as qa-token--script-")).toBeVisible();
	const subtitle = drawer().getByText("Organization: everything in it", { exact: true }).element();
	expect(subtitle.scrollWidth).toBeLessThanOrEqual(subtitle.clientWidth);
	await drawer().getByRole("button", { name: "Create token", exact: true }).click();
	const created = page.getByRole("dialog", { name: "Token created", exact: true });
	await expect.element(created.getByText("qa-token--script-", { exact: true })).toBeVisible();
	expect(api.requests(TokenService, "createToken")[0]).toMatchObject({
		name: "qa-token--script-",
		entityType: EntityType.ORGANIZATION,
		entityId: "org-acme",
	});
	const secret = () => created.element().querySelector<HTMLElement>("[data-secret-value]")!;
	const block = () => page.elementLocator(created.element().querySelector('[data-slot="code-block"]')!);
	await expect.element(created.getByText(/^Copy it now\./)).toBeVisible();
	expect(secret().innerText).toMatch(/^•+$/);
	for (const label of ["Hidden token", "Curl command, token masked"])
		await expect.element(created.getByRole("img", { name: label, exact: true })).toBeVisible();
	await created.getByRole("button", { name: "Show token", exact: true }).click();
	expect(secret().innerText).toBe(credential);
	await expect.element(block()).not.toMatchTextContent(credential);
	await expect.element(block()).toMatchTextContent("Bearer ***");
	for (const text of ["$LOCO_TOKEN", "Example usage", "In CI, save the token"])
		await expect.element(created.getByText(text, { exact: false })).not.toBeInTheDocument();
	await created.getByRole("button", { name: "Hide token", exact: true }).click();
	expect(secret().innerText).toMatch(/^•+$/);
	expect(created.element().innerHTML).not.toContain(credential);
	await created.getByRole("button", { name: "Copy token", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(credential);
	await block().hover();
	await block().getByRole("button", { name: "Copy code", exact: true }).click();
	expect(copy.mock.lastCall?.[0]).toContain(`Authorization: Bearer ${credential}`);
	expect(copy.mock.lastCall?.[0]).toContain("TokenService/GetScopes");
	await created.getByRole("button", { name: "Show token in curl", exact: true }).click();
	await expect.element(block()).toMatchTextContent(credential);
	await created.getByRole("button", { name: "Hide token in curl", exact: true }).click();
	expect(created.element().innerHTML).not.toContain(credential);
	await created.getByRole("button", { name: "Show token in curl", exact: true }).click();
	await created.getByRole("button", { name: "Show token", exact: true }).click();
	for (const pre of created.element().querySelectorAll("pre"))
		expect(pre.scrollWidth).toBeLessThanOrEqual(pre.clientWidth);
	await userEvent.keyboard("{Escape}");
	await expect.element(created).not.toBeInTheDocument();
});

test("the row actions remain reachable without a needless horizontal table scroller", async () => {
	await page.viewport(1280, 800);
	await setup();
	await page.getByRole("button", { name: "Actions for ci-source" }).click();
	await expect.element(page.getByRole("menuitem", { name: "Duplicate", exact: true })).toBeVisible();
	const table = page.getByRole("table").element().parentElement!;
	expect(table.scrollWidth).toBeLessThanOrEqual(table.clientWidth);
});

test("keyboard workspace expansion shows organization-inherited access", async () => {
	await setup();
	await page.getByRole("button", { name: "New token", exact: true }).first().click();
	const search = drawer().getByLabelText("Add a workspace or resource", { exact: true });
	const options = page.getByRole("listbox");
	const workspace = options.getByRole("option", { name: /^sibling/ });
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await search.fill("sibling");
	await expect.element(workspace).toHaveAttribute("data-highlighted", "");
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(search).toHaveValue("sibling/");
	await search.fill("");
	await options.getByRole("option", { name: /^acme/ }).click();
	await expect.element(drawer().getByRole("group", { name: "Level for acme" })).toBeVisible();
	await search.fill("shared/front");
	await expect.element(options.getByRole("option", { name: /^storefront-web/ })).toMatchTextContent("Included in acme");
});

test("duplicate waits for one batched resource inventory and resolves its parent without individual lookups", async () => {
	const api = tokenApi(true);
	const names = api.hold<{ resources: typeof resources }>();
	api.on(ResourceService, {
		listOrgResources: async (request) =>
			request.resourceIds.includes("res-inventory") ? await names.response : { resources },
	});
	await setup(api);
	await expect
		.poll(() =>
			api
				.requests(ResourceService, "listOrgResources")
				.filter((request) => request.resourceIds.includes("res-inventory")),
		)
		.toHaveLength(1);
	await page.getByRole("button", { name: "Actions for inherits" }).click();
	await page.getByRole("menuitem", { name: "Duplicate" }).click();
	await expect.element(drawer()).not.toBeInTheDocument();
	names.release({ resources: [resources[1]!] });
	await expect.element(drawer().getByRole("group", { name: "Level for inventory-api" })).toBeVisible();
	await expect.element(drawer().getByText("sibling", { exact: true })).toBeVisible();
	expect(
		api
			.requests(ResourceService, "listOrgResources")
			.filter((request) => request.resourceIds.includes("res-inventory")),
	).toHaveLength(1);
	expect(api.requests(ResourceService, "getResource")).toHaveLength(0);
	expect(api.requests(WorkspaceService, "getWorkspace").every((request) => request.workspaceId === "ws-shared")).toBe(
		true,
	);
});

test("slash focuses page search and allows immediate typing", async () => {
	await setup();
	const search = page.getByRole("textbox", {
		name: "Search tokens",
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

test("slash preserves modified keys, dialog focus and text editing", async () => {
	await setup();
	const search = page.getByRole("textbox", {
		name: "Search tokens",
		exact: true,
	});
	await expect.element(search).toBeVisible();
	if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
	for (const key of ["{Control>}/{/Control}", "{Meta>}/{/Meta}", "{Alt>}/{/Alt}"]) await userEvent.keyboard(key);
	await expect.element(search).not.toHaveFocus();
	// Some keyboard layouts produce / with Shift (for example Shift+7 in German).
	document.body.dispatchEvent(
		new KeyboardEvent("keydown", { key: "/", shiftKey: true, bubbles: true, cancelable: true }),
	);
	await expect.element(search).toHaveFocus();
	await page.getByRole("button", { name: "New token", exact: true }).first().click();
	await expect.element(drawer()).toBeVisible();
	const name = drawer().getByLabelText("Name", { exact: true });
	await name.fill("path");
	await userEvent.keyboard("/");
	await expect.element(name).toHaveValue("path/");
	const close = drawer().getByRole("button", { name: "Close", exact: true });
	close.element().focus();
	await userEvent.keyboard("/");
	await expect.element(close).toHaveFocus();
});

test("closing New token before the reply lists the token and opens an empty form next time", async () => {
	const api = tokenApi();
	const held = api.hold<{ token: string }>();
	api.on(TokenService, { createToken: async () => await held.response });
	await setup(api);
	await page.getByRole("button", { name: "Actions for ci-source" }).click();
	await page.getByRole("menuitem", { name: "Duplicate" }).click();
	await drawer().getByRole("button", { name: "Create token", exact: true }).click();
	await expect.poll(() => api.requests(TokenService, "createToken")).toHaveLength(1);
	await drawer().getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(drawer()).not.toBeInTheDocument();
	const before = api.requests(TokenService, "listTokens").length;
	held.release({ token: credential });
	await expect.poll(() => api.requests(TokenService, "listTokens").length).toBeGreaterThan(before);
	await page.getByRole("button", { name: "New token", exact: true }).click();
	await expect.element(drawer().getByLabelText("Name", { exact: true })).toHaveValue("");
	await expect.element(page.getByRole("dialog", { name: "Token created", exact: true })).not.toBeInTheDocument();
});
