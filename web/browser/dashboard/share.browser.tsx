import { create, fromJson, toBinary, type MessageInitShape } from "@bufbuild/protobuf";
import { base64Encode } from "@bufbuild/protobuf/wire";
import { Code, ConnectError } from "@connectrpc/connect";
import { ResourceSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import {
	DashboardLayoutSchema,
	DashboardWidgetSchema,
	DeploymentsFilter,
	ResourceMetric,
	type DashboardWidget,
} from "@gen/loco/user/v1/preferences_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { cleanup } from "vitest-browser-react";

import { keepSharedLayout, MAX_LAYOUT_PAYLOAD } from "@/lib/shared-layout";

import type { FakeApi } from "../fixture";
import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const OTHER_ENV_ID = "0198f2c4-7b1e-7c3a-9d52-000000000001";

const widget = (init: MessageInitShape<typeof DashboardWidgetSchema>) => create(DashboardWidgetSchema, init);
const theirs = [
	widget({
		id: "a",
		width: 24,
		height: 14,
		rangeSeconds: 3600,
		settings: { case: "deployments", value: { filter: DeploymentsFilter.FAILED } },
	}),
	widget({ id: "b", width: 12, height: 9, settings: { case: "jobs", value: {} } }),
];
const mine = [widget({ id: "mine", width: 12, height: 9, settings: { case: "builds", value: {} } })];

const linkTo = (payload: string) => `${location.origin}/dashboard#layout=${payload}`;
const encode = (widgets: DashboardWidget[]) =>
	base64Encode(toBinary(DashboardLayoutSchema, create(DashboardLayoutSchema, { widgets })), "url");
const linkOf = (widgets: DashboardWidget[]) => linkTo(`1.${String(widgets.length)}.${encode(widgets)}`);

const dialog = () => page.getByRole("dialog", { name: "Import dashboard", exact: true });
const inDialog = (name: string) => dialog().getByRole("button", { name, exact: true });
const button = (name: string) => page.getByRole("button", { name, exact: true });
const field = () => page.getByRole("textbox", { name: "Share link", exact: true });
const menuItem = (name: string) => page.getByRole("menuitem", { name, exact: true });
const choose = async (name: string) => {
	await button("Dashboard actions").click();
	await menuItem(name).click();
};
const saved = (api: FakeApi) => api.preferences.dashboards.get("env-1");
const writes = (api: FakeApi) => api.requests(UserService, "updatePreferences").length;
/** Widgets without their ids, which an import replaces. */
const contents = (widgets: DashboardWidget[] | undefined) =>
	widgets?.map((w) => ({ width: w.width, height: w.height, rangeSeconds: w.rangeSeconds, settings: w.settings }));

function reader(layout = mine) {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", layout);
	return api;
}

/** Loads the dashboard the way a browser opening `link` does. */
async function open(link: string, api = reader()) {
	history.replaceState(null, "", `${location.pathname}${new URL(link).hash}`);
	keepSharedLayout();
	await setup("dashboard", desktop, api);
	return api;
}

/** Loads the dashboard again in the same tab. */
async function reload(api: FakeApi) {
	await cleanup();
	keepSharedLayout();
	await setup("dashboard", desktop, api);
	await expect.element(button("Dashboard actions")).toBeVisible();
}

async function copiedLink(layout: DashboardWidget[]) {
	const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await setup("dashboard", desktop, reader(layout));
	await choose("Copy link");
	await expect.element(page.getByText("Link copied", { exact: true })).toBeVisible();
	const link = write.mock.calls[0]![0];
	write.mockRestore();
	await cleanup();
	return link;
}

test("a copied link gives its reader the same layout", async () => {
	const link = await copiedLink(theirs);
	expect(new URL(link).pathname).toBe("/dashboard");
	expect(new URL(link).search).toBe("");

	const api = await open(link);
	expect(location.hash).toBe("");
	await expect.element(field()).toHaveValue(link);
	await expect.element(dialog()).toHaveFocus();
	await expect.element(dialog()).toMatchTextContent("2 widgets");
	expect(writes(api)).toBe(0);
	await page.getByRole("radio", { name: /^Replace/ }).click();
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(contents(saved(api))).toEqual(contents(theirs));
});

const logs = widget({
	id: "l",
	width: 12,
	height: 9,
	settings: { case: "logs", value: { query: "user:ada@example.test" } },
});

test.each([
	["a copied link carries none", async () => await copiedLink([logs])],
	["a link written by hand gives none", async () => await Promise.resolve(linkOf([logs]))],
])("of log queries, %s", async (_, link) => {
	const api = await open(await link());
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(saved(api)!.at(-1)!.settings).toMatchObject({ case: "logs", value: { query: "" } });
});

test("adding below keeps the reader's widgets", async () => {
	const api = await open(linkOf(theirs));
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(contents(saved(api))).toEqual(contents([...mine, ...theirs]));
	expect(new Set(saved(api)!.map((w) => w.id)).size).toBe(3);
});

test("a layout with no room left is replaced only once the person picks that", async () => {
	const full = Array.from({ length: 29 }, (_, i) =>
		widget({ id: `w-${String(i)}`, width: 6, height: 5, settings: { case: "allocated", value: {} } }),
	);
	const api = await open(linkOf(theirs), reader(full));
	await expect.element(page.getByRole("radio", { name: /^Add below/ })).toBeDisabled();
	await expect.element(page.getByRole("radio", { name: /^Replace/ })).not.toBeChecked();
	await expect.element(inDialog("Import")).toBeDisabled();
	await page.getByRole("radio", { name: /^Replace/ }).click();
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(contents(saved(api))).toEqual(contents(theirs));
});

test("the header shows New resource and the actions menu, and the rest sits in the menu", async () => {
	await setup("dashboard", desktop, reader());
	await expect.element(button("New resource")).toBeVisible();
	await expect.element(button("Customize")).not.toBeInTheDocument();
	await expect.element(button("Copy link")).not.toBeInTheDocument();
	await expect.element(button("Import")).not.toBeInTheDocument();
	await button("Dashboard actions").click();
	await expect.element(menuItem("Customize")).toBeVisible();
	await expect.element(menuItem("Copy link")).toBeVisible();
	await expect.element(menuItem("Import")).toBeVisible();
});

test("an empty layout has no Copy link in the menu", async () => {
	await setup("dashboard", desktop, reader([]));
	await button("Dashboard actions").click();
	await expect.element(menuItem("Import")).toBeVisible();
	await expect.element(menuItem("Copy link")).not.toBeInTheDocument();
});

test("the keyboard opens the dashboard actions menu and activates Import", async () => {
	await setup("dashboard", desktop, reader());
	button("Dashboard actions").element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(menuItem("Customize")).toHaveFocus();
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(menuItem("Copy link")).toHaveFocus();
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(menuItem("Import")).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await expect.element(field()).toHaveFocus();
});

test("Customize from the menu enters customize mode and hides the menu", async () => {
	await setup("dashboard", desktop, reader());
	await choose("Customize");
	await expect.element(button("Done")).toBeVisible();
	await expect.element(button("Add widget")).toBeVisible();
	await expect.element(button("Dashboard actions")).not.toBeInTheDocument();
});

test("a pasted link is previewed and imported", async () => {
	const api = reader();
	await setup("dashboard", desktop, api);
	await choose("Import");
	await expect.element(field()).toHaveFocus();
	await expect.element(inDialog("Import")).toBeDisabled();
	await field().fill(linkOf(theirs));
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(saved(api)).toHaveLength(3);
});

test.each(["Cancel", "Escape"])("%s changes nothing, and a reload does not ask again", async (how) => {
	const api = await open(linkOf(theirs));
	await expect.element(dialog()).toBeVisible();
	if (how === "Escape") await userEvent.keyboard("{Escape}");
	else await inDialog("Cancel").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	await reload(api);
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(writes(api)).toBe(0);
});

test("a reload after an import does not import again", async () => {
	const api = await open(linkOf(theirs));
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	await reload(api);
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(writes(api)).toBe(1);
});

test("a save under way keeps the dialog open, and a failed one can be tried again", async () => {
	const api = reader();
	const held = api.hold<object>();
	let attempts = 0;
	api.on(UserService, {
		updatePreferences: async ({ environment }) => {
			attempts += 1;
			if (attempts === 1) await held.response;
			api.preferences.dashboards.set("env-1", environment!.dashboard!.widgets);
			return {};
		},
	});
	await open(linkOf(theirs), api);
	await inDialog("Import").click();
	await expect.element(inDialog("Cancel")).toBeDisabled();
	await expect.element(inDialog("Close")).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(dialog()).toBeVisible();

	held.fail(new ConnectError("the database is away", Code.Unavailable));
	await expect.element(dialog()).toMatchTextContent("Couldn’t save your layout");
	await expect.element(inDialog("Cancel")).toBeEnabled();
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	expect(contents(saved(api))).toEqual(contents([...mine, ...theirs]));
});

test("loading the page during a save does not ask again", async () => {
	const api = reader();
	const held = api.hold<object>();
	api.on(UserService, {
		updatePreferences: async () => {
			await held.response;
			return {};
		},
	});
	await open(linkOf(theirs), api);
	await inDialog("Import").click();
	await expect.element(inDialog("Cancel")).toBeDisabled();
	await reload(api);
	await expect.element(dialog()).not.toBeInTheDocument();
});

test("a widget naming a resource of another environment asks for another one", async () => {
	const elsewhere = "0198f2c4-7b1e-7c3a-9d52-000000000002";
	const staging = create(ResourceSchema, {
		id: elsewhere,
		workspaceId: "wks-1",
		slug: "staging-only",
		name: "staging-only",
		environments: [{ environmentId: OTHER_ENV_ID }],
	});
	const api = reader().on(ResourceService, {
		// The resource exists in the workspace and is configured in another environment only.
		listWorkspaceResources: (request) => {
			const outside = request.environmentScoped && request.environmentId !== OTHER_ENV_ID;
			return { resources: request.resourceIds.includes(elsewhere) && !outside ? [staging] : [] };
		},
	});
	const chart = widget({
		id: "c",
		width: 12,
		height: 9,
		settings: { case: "resourceChart", value: { resourceId: elsewhere, metric: ResourceMetric.CPU } },
	});
	await open(linkOf([chart]), api);
	await expect
		.element(dialog())
		.toMatchTextContent("1 widget names a resource that production doesn’t have or you can’t read.");
	await inDialog("Import").click();
	await expect.element(dialog()).not.toBeInTheDocument();
	await expect
		.element(page.getByRole("region", { name: "Resource chart", exact: true }))
		.toMatchTextContent("The chosen resource is unavailable");
});

const tooWide = widget({ id: "x", width: 40, height: 9, settings: { case: "jobs", value: {} } });
const newKind = widget({ id: "y", width: 12, height: 9 });
// JSON takes an enum by number, one the proto does not define included.
const newChoice = fromJson(DashboardWidgetSchema, { id: "z", width: 12, height: 9, resourceChart: { metric: 99 } });

test.each([
	["is not base64", linkTo("2.2.@@@"), "This link is broken."],
	["is cut short", linkOf(theirs).slice(0, -5), "This link is broken."],
	["holds no widgets", linkTo("2.0."), "This link is broken."],
	["is cut between two widgets", linkTo(`2.2.${encode([theirs[0]!])}`), "This link is broken."],
	["breaks a limit of a saved layout", linkOf([tooWide]), "This link is broken."],
	["repeats a widget id", linkOf([theirs[0]!, theirs[0]!]), "This link is broken."],
	["is oversized", linkTo(`2.${"A".repeat(MAX_LAYOUT_PAYLOAD)}`), "This link is too large"],
	["has a newer format", linkTo("3.AAAA"), "This link is from a newer version of Loco."],
	["has a newer choice in a setting", linkOf([newChoice]), "This link is from a newer version of Loco."],
	["has a newer kind of widget", linkOf([newKind]), "This link is from a newer version of Loco."],
])("a link that %s says so and imports nothing", async (_, link, message) => {
	const api = await open(link);
	await expect.element(dialog()).toMatchTextContent(message);
	await expect.element(inDialog("Import")).toBeDisabled();
	expect(writes(api)).toBe(0);
});
