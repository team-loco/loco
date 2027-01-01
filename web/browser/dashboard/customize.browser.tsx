import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { cleanup } from "vitest-browser-react";

import type { FakeApi } from "../fixture";
import { defaultLayout, widgetDefaults } from "../widget-defaults";
import { dashboardApi, desktop, setup, startCustomizing } from "./dashboard-fixture";

const DEFAULT_NAMES = [
	"Requests",
	"Errors",
	"Bandwidth out",
	"Allocated",
	"Service map",
	"Error events",
	"Deployments",
	"Builds",
	"Jobs",
];

const button = (name: string | RegExp) => page.getByRole("button", { name, exact: true });
const widget = (name: string) => page.getByRole("group", { name: `${name} widget`, exact: true });
const names = () =>
	page
		.getByRole("group", { name: / widget$/ })
		.elements()
		.map((element) => element.getAttribute("aria-label")!.replace(/ widget$/, ""));
const section = (name: string) => page.getByRole("region", { name, exact: true });
const bar = () => page.getByText("Unsaved changes", { exact: true });
const saved = (api: FakeApi) => api.preferences.dashboards.get("env-1");
const kinds = (widgets: DashboardWidget[] | undefined) => widgets?.map((w) => w.settings.case);
const pick = (...ids: string[]) => ids.map((id) => widgetDefaults(true).find((w) => w.id === id)!);
const DEFAULT_COUNT = defaultLayout(false).length;

async function customize(api = dashboardApi()) {
	const screen = await setup("dashboard", desktop, api);
	await startCustomizing();
	await expect.element(button("Add widget")).toBeVisible();
	return { ...screen, api };
}

const centre = (element: Element) => {
	const box = element.getBoundingClientRect();
	return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};

test("a saved layout is what the next load draws", async () => {
	const { api } = await customize();
	expect(names()).toEqual(DEFAULT_NAMES);
	await button("Remove Errors").click();
	await expect.element(bar()).toBeVisible();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	await expect.element(page.getByRole("group", { name: /^Errors: / })).not.toBeInTheDocument();
	expect(kinds(saved(api))).not.toContain("errors");
	expect(saved(api)).toHaveLength(DEFAULT_COUNT - 1);

	await cleanup();
	await setup("dashboard", desktop, api);
	await expect.element(section("Deployments")).toBeVisible();
	await expect.element(page.getByRole("group", { name: /^Requests: / })).toBeVisible();
	await expect.element(page.getByRole("group", { name: /^Errors: / })).not.toBeInTheDocument();
});

test("discard returns to the saved layout and writes nothing", async () => {
	const { api } = await customize();
	await button("Remove Deployments").click();
	await expect.element(widget("Deployments")).not.toBeInTheDocument();
	await button("Discard").click();
	await expect.element(section("Deployments")).toBeVisible();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("Done leaves a draft with no changes", async () => {
	await customize();
	await expect.element(bar()).not.toBeInTheDocument();
	await button("Done").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
});

const box = (element: Element) => element.getBoundingClientRect();
const place = (api: FakeApi, id: string) => {
	const w = saved(api)?.find((one) => one.id === id);
	return w && [w.x, w.y, w.width, w.height];
};
const at = (id: string, x: number, y: number, width: number, height: number) => ({
	...pick(id)[0]!,
	x,
	y,
	width,
	height,
});

/** Presses at a point, moves through the others and lets go. One call for each step: the grid renders between them. */
async function drag(from: { x: number; y: number }, ...through: { x: number; y: number }[]) {
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + 10, y: from.y } }]);
	for (const coords of through) await userEvent.pointer([{ coords }]);
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
}

test("a tile dragged to the left of a wide widget stays there after a reload", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [
		at("requests", 0, 0, 6, 5),
		at("builds", 6, 5, 18, 9),
		at("jobs", 6, 0, 18, 5),
	]);
	await customize(api);
	const from = centre(button("Move Requests").element());
	const target = box(widget("Builds").element());
	await drag(from, { x: from.x, y: target.top + 60 });
	await expect.element(bar()).toBeVisible();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();

	await cleanup();
	await setup("dashboard", desktop, api);
	const tile = page.getByRole("group", { name: /^Requests: / });
	await expect.element(tile).toBeVisible();
	expect(box(tile.element()).right).toBeLessThan(box(section("Builds").element()).left);
});

test("a widget dropped on another pushes it down, and the page draws it where Customize did", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 9), at("jobs", 0, 9, 12, 7)]);
	await customize(api);
	const from = centre(button("Move Jobs").element());
	await drag(from, { x: from.x, y: box(widget("Builds").element()).top + 12 });
	await expect.poll(names).toEqual(["Jobs", "Builds"]);
	await expect.poll(() => box(widget("Builds").element()).top).toBeGreaterThan(box(widget("Jobs").element()).bottom);
	const top = 7 * 40;
	await expect.poll(() => box(widget("Builds").element()).top - box(widget("Jobs").element()).top).toBeCloseTo(top, 0);
	await button("Save").click();
	await expect.element(section("Builds")).toBeVisible();
	expect(place(api, "jobs")).toEqual([0, 0, 12, 7]);
	expect(place(api, "builds")).toEqual([0, 7, 12, 9]);
	expect(box(section("Builds").element()).top - box(section("Jobs").element()).top).toBeCloseTo(top, 0);
});

test("a widget dropped below the others comes back up to them", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 5), at("jobs", 0, 5, 12, 5)]);
	await customize(api);
	const start = box(widget("Jobs").element()).top;
	const from = centre(button("Move Jobs").element());
	await drag(from, { x: from.x, y: from.y + 200 });
	await expect.poll(() => box(widget("Jobs").element()).top).toBeCloseTo(start, 0);
	await expect.element(bar()).not.toBeInTheDocument();
});

test("a tile of the smallest size holds its number and its chips", async () => {
	const api = dashboardApi();
	const requests = at("requests", 0, 0, 4, 5);
	api.preferences.dashboards.set("env-1", [
		{
			...requests,
			rangeSeconds: 3600,
			settings: { case: "requests", value: { ...requests.settings.value, resourceIds: ["res-0"] } },
		} as DashboardWidget,
		at("builds", 0, 5, 12, 9),
	]);
	await setup("dashboard", desktop, api);
	const tile = page.getByRole("group", { name: /^Requests: / });
	await expect.element(tile).toMatchTextContent("Past hour");
	expect(box(tile.element()).height).toBeCloseTo(5 * 40 - 16, 0);
	const number = tile.element().querySelector("[data-slot=stat-value]")!;
	expect(box(number).bottom).toBeLessThan(box(tile.element()).bottom);
});

test("dragging the corner makes a widget wider and taller", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 9), at("jobs", 0, 9, 12, 7)]);
	await customize(api);
	const before = box(widget("Builds").element());
	const from = centre(widget("Builds").element().querySelector("[data-slot=resize]")!);
	await drag(from, { x: from.x + before.width / 3, y: from.y + 120 });
	await expect.poll(() => box(widget("Builds").element()).height).toBeCloseTo(before.height + 120, 0);
	await button("Save").click();
	await expect.poll(() => place(api, "builds")).toEqual([0, 0, 16, 12]);
	expect(place(api, "jobs")).toEqual([0, 12, 12, 7]);
});

test("a list scrolls inside a short card", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("deployments", 0, 0, 24, 5)]);
	await setup("dashboard", desktop, api);
	const deployments = section("Deployments");
	await expect.element(deployments.getByRole("table")).toBeInTheDocument();
	await expect.poll(() => box(deployments.element()).height).toBeCloseTo(5 * 40 - 16, 0);
	const card = deployments.element().lastElementChild!;
	await expect.poll(() => card.scrollHeight).toBeGreaterThan(card.clientHeight);
});

test("the arrow keys move a widget, and with Shift resize it", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 9), at("jobs", 0, 9, 12, 7)]);
	await customize(api);
	const grip = button("Move Builds");
	grip.element().focus();
	await userEvent.keyboard("{ArrowDown}");
	await expect.poll(names).toEqual(["Jobs", "Builds"]);
	await expect.element(grip).toHaveFocus();
	await userEvent.keyboard("{ArrowRight}{Shift>}{ArrowRight}{ArrowDown}{/Shift}");
	await expect
		.element(page.getByText("Builds: column 2, row 8, 13 columns wide, 10 rows tall", { exact: true }))
		.toBeInTheDocument();
	await button("Save").click();
	await expect.poll(() => place(api, "builds")).toEqual([1, 7, 13, 10]);
});

test("Before shows the layout the changes started from, and After brings them back", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 9), at("jobs", 12, 0, 12, 9)]);
	await customize(api);
	const start = box(widget("Builds").element());
	button("Move Builds").element().focus();
	await userEvent.keyboard("{Shift>}{ArrowDown}{/Shift}");
	await button("Remove Jobs").click();

	await button("Before").click();
	await expect.element(section("Jobs")).toBeVisible();
	expect(box(section("Builds").element()).height).toBeCloseTo(start.height, 0);
	await expect.element(button("Move Builds")).not.toBeInTheDocument();
	await expect.element(button("Add widget")).toBeDisabled();
	await expect.element(button("Reset to default")).toBeDisabled();
	await expect.element(button("Save")).toBeDisabled();

	await button("After").click();
	await expect.element(widget("Builds")).toBeVisible();
	await expect.element(section("Jobs")).not.toBeInTheDocument();
	await button("Save").click();
	await expect.poll(() => place(api, "builds")).toEqual([0, 0, 12, 10]);
	expect(saved(api)).toHaveLength(1);
});

test("narrow windows stack the widgets, which can still be removed", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [at("builds", 0, 0, 12, 9), at("jobs", 12, 0, 12, 7)]);
	await setup("dashboard", [390, 844], api);
	await startCustomizing();
	expect(box(widget("Jobs").element()).top).toBeGreaterThan(box(widget("Builds").element()).bottom);
	await expect.element(button("Move Jobs")).not.toBeInTheDocument();
	await button("Remove Jobs").click();
	await expect.element(bar()).toBeVisible();
});

test("a kind is added twice, each widget under its own id", async () => {
	const { api } = await customize();
	await button("Add widget").click();
	const sheet = page.getByRole("dialog", { name: "Add widget", exact: true });
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await expect.element(sheet).toMatchTextContent("3 on the dashboard");
	await userEvent.keyboard("{Escape}");
	await expect.element(bar()).toBeVisible();
	await expect.element(widget("Deployments 3")).toBeVisible();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	const ids = saved(api)!.map((w) => w.id);
	expect(new Set(ids).size).toBe(DEFAULT_COUNT + 2);
	await expect.poll(() => page.getByRole("region", { name: "Deployments", exact: true }).elements()).toHaveLength(3);
});

test("adding stops at 30 widgets and says why", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set(
		"env-1",
		Array.from({ length: 30 }, (_, i) => ({
			...pick("allocated")[0]!,
			id: `allocated-${String(i)}`,
		})),
	);
	await customize(api);
	await button("Add widget").click();
	await expect.element(page.getByText("A dashboard holds up to 30 widgets.", { exact: false })).toBeVisible();
	await expect.element(button("Add Requests")).toBeDisabled();
});

test("a failed save keeps the draft and says why", async () => {
	const api = dashboardApi().on(UserService, {
		updatePreferences: () => {
			throw new ConnectError("store is down", Code.Unavailable);
		},
	});
	await customize(api);
	await button("Remove Jobs").click();
	await button("Save").click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t save your layout");
	await expect.element(widget("Jobs")).not.toBeInTheDocument();
	await expect.element(bar()).toBeVisible();
	await button("Discard").click();
	await expect.element(section("Jobs")).toBeVisible();
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
});

/** A dashboard whose workspace reads answer with the code from the moment the test names one. */
function refusingWorkspace() {
	let refusal: Code | undefined;
	const api = dashboardApi().on(WorkspaceService, {
		getWorkspace: () => {
			if (refusal !== undefined) throw new ConnectError("refused", refusal);
			return { workspace: { id: "wks-1", orgId: "org-1", name: "shared", resourceCount: 3 } };
		},
	});
	return { api, refuse: (code: Code) => (refusal = code) };
}

test("a failed refresh of the workspace keeps the draft", async () => {
	const { api, refuse } = refusingWorkspace();
	const { queryClient } = await customize(api);
	await button("Remove Jobs").click();
	refuse(Code.Unavailable);
	await queryClient.invalidateQueries();
	expect(api.requests(WorkspaceService, "getWorkspace").length).toBeGreaterThan(1);
	await button("Remove Builds").click();
	await expect.element(bar()).toBeVisible();
});

for (const [name, code] of [
	["not found", Code.NotFound],
	["permission denied", Code.PermissionDenied],
] as const) {
	test(`a refresh that answers ${name} takes the dashboard off the page`, async () => {
		const { api, refuse } = refusingWorkspace();
		const { queryClient } = await customize(api);
		refuse(code);
		await queryClient.invalidateQueries();
		await expect.element(button("Add widget")).not.toBeInTheDocument();
		await expect.element(section("Deployments")).not.toBeInTheDocument();
	});
}

test("an untouched draft has no changes after a save from elsewhere", async () => {
	const { api, queryClient } = await customize();
	api.preferences.dashboards.set("env-1", pick("builds"));
	await queryClient.invalidateQueries();
	await expect.element(bar()).not.toBeInTheDocument();
	await button("Done").click();
	await expect.element(section("Builds")).toBeVisible();
	await expect.element(section("Deployments")).not.toBeInTheDocument();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("an edited draft counts its own changes after a save from elsewhere", async () => {
	const { api, queryClient } = await customize();
	await button("Remove Jobs").click();
	api.preferences.dashboards.set("env-1", pick("builds"));
	await queryClient.invalidateQueries();
	await expect.element(bar()).toBeVisible();
	expect(names()).toEqual(DEFAULT_NAMES.filter((name) => name !== "Jobs"));
	await button("Save").click();
	await expect.poll(() => saved(api)).toHaveLength(DEFAULT_COUNT - 1);
});

test("leaving while a save is under way asks first", async () => {
	const api = twoEnvironments();
	const held = api.hold<Record<string, never>>();
	api.on(UserService, { updatePreferences: async () => await held.response });
	const { router } = await customize(api);
	await button("Remove Jobs").click();
	await button("Save").click();
	void router.navigate("/org/org-1/wks/wks-1?env=staging");
	const dialog = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
	await expect.element(dialog).toBeVisible();
	held.fail(new ConnectError("store is down", Code.Unavailable));
	await dialog.getByRole("button", { name: "Keep editing" }).click();
	await expect.element(bar()).toBeVisible();
});

test("a failed reset says so", async () => {
	const api = dashboardApi().on(UserService, {
		updatePreferences: () => {
			throw new ConnectError("store is down", Code.Unavailable);
		},
	});
	await customize(api);
	await button("Reset to default").click();
	await button("Reset layout").click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t reset your layout");
});
test("a widget of an unknown kind is not drawn and stays in the layout", async () => {
	const later = {
		...create(DashboardWidgetSchema, { id: "later", y: 40, width: 6, height: 5 }),
		// Field 30 of the widget's settings, empty.
		$unknown: [{ no: 30, wireType: 2, data: new Uint8Array([0]) }],
	};
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [...pick("builds"), later]);
	await customize(api);
	expect(names()).toEqual(["Builds"]);
	button("Move Builds").element().focus();
	await userEvent.keyboard("{Shift>}{ArrowRight}{/Shift}");
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(api)!.map((w) => w.id)).toEqual(["builds", "later"]);
	expect(saved(api)![1]!.$unknown).toEqual(later.$unknown);
});

const twoEnvironments = () =>
	dashboardApi().on(EnvironmentService, {
		listEnvironments: () => ({
			environments: [
				{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
				{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
			],
		}),
	});

test("switching environment with changes asks, and the draft stays behind", async () => {
	const { api, router } = await customize(twoEnvironments());
	await button("Remove Jobs").click();
	await router.navigate("/org/org-1/wks/wks-1?env=staging");
	const dialog = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
	await expect.element(dialog).toMatchTextContent("your dashboard layout");
	await dialog.getByRole("button", { name: "Discard changes" }).click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	await expect.element(section("Jobs")).toBeVisible();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("reset returns to the default layout", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", pick("builds"));
	await customize(api);
	await button("Reset to default").click();
	await button("Reset layout").click();
	await expect.element(section("Deployments")).toBeVisible();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(api)).toBeUndefined();
	expect(api.requests(UserService, "updatePreferences")).toMatchObject([
		{ environmentId: "env-1", resetDashboard: true },
	]);
});

test("an empty layout offers to add a widget", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", []);
	await setup("dashboard", desktop, api);
	await expect.element(page.getByText("No widgets")).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Time range" })).not.toBeInTheDocument();
	await button("Add widget").click();
	await button("Add Builds").click();
	await userEvent.keyboard("{Escape}");
	await expect.element(widget("Builds")).toBeVisible();
	await expect.element(bar()).toBeVisible();
});

test("the range switch shows only while a widget follows it", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", pick("deployments", "allocated"));
	await setup("dashboard", desktop, api);
	await expect.element(section("Deployments")).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Time range" })).not.toBeInTheDocument();
	await startCustomizing();
	await button("Add widget").click();
	await button("Add Requests").click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("group", { name: "Time range" })).toBeVisible();
});

test("a hosted installation moves and removes Spend like any tile", async () => {
	const api = dashboardApi();
	api.preferences.multiTenant = true;
	await customize(api);
	await button("Remove Spend").click();
	await button("Save").click();
	await expect.poll(() => kinds(saved(api))).not.toContain("spend");
});

test("nothing is drawn before the layout answers", async () => {
	const api = dashboardApi();
	const held = api.hold<{ environment: { dashboard: { widgets: DashboardWidget[] } } }>();
	api.on(UserService, {
		getPreferences: async (request) => (request.environmentId === "" ? {} : await held.response),
	});
	await setup("dashboard", desktop, api);
	await expect.element(page.getByRole("heading", { level: 1, name: "Dashboard" })).toBeVisible();
	await expect.element(section("Deployments")).not.toBeInTheDocument();
	await expect.element(button("Dashboard actions")).not.toBeInTheDocument();
	held.release({ environment: { dashboard: { widgets: pick("builds") } } });
	await expect.element(section("Builds")).toBeVisible();
	await expect.element(section("Deployments")).not.toBeInTheDocument();
});

test("a layout that cannot load shows the error with Retry, not the default", async () => {
	let down = true;
	const api = dashboardApi().on(UserService, {
		getPreferences: (request) => {
			if (down && request.environmentId !== "") throw new ConnectError("store is down", Code.Internal);
			return { environment: { dashboard: { widgets: pick("builds") } } };
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(button("Retry")).toBeVisible();
	await expect.element(section("Deployments")).not.toBeInTheDocument();
	down = false;
	await button("Retry").click();
	await expect.element(section("Builds")).toBeVisible();
});

test("retrying the layout keeps the error and its Retry button until the request settles", async () => {
	const api = dashboardApi();
	const failedRetry = api.hold<Record<string, never>>();
	const recoveredRetry = api.hold<{ environment: { dashboard: { widgets: DashboardWidget[] } } }>();
	let reads = 0;
	api.on(UserService, {
		getPreferences: async (request) => {
			if (request.environmentId === "") return {};
			reads += 1;
			if (reads === 1) throw new ConnectError("store is down", Code.Internal);
			if (reads === 2) return await failedRetry.response;
			return await recoveredRetry.response;
		},
	});
	await setup("dashboard", desktop, api);
	const error = page.getByRole("alert");
	const retrying = page.getByRole("button", { name: /Retrying$/ });
	await expect.element(error).toMatchTextContent("Couldn’t load the dashboard layout");
	await button("Retry").click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load the dashboard layout");
	failedRetry.fail(new ConnectError("store is down", Code.Internal));
	await expect.element(button("Retry")).toBeEnabled();
	await button("Retry").click();
	await expect.poll(() => reads).toBe(3);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load the dashboard layout");
	recoveredRetry.release({ environment: { dashboard: { widgets: pick("builds") } } });
	await expect.element(section("Builds")).toBeVisible();
	await expect.element(error).not.toBeInTheDocument();
});
