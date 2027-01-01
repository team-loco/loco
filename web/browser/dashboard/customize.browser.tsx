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
const bar = () => page.getByText(/unsaved changes?$/);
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
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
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

test("a widget moves by keyboard", async () => {
	const { api } = await customize();
	const handle = button("Move Requests");
	handle.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(page.getByText("Picked up Requests.")).toBeInTheDocument();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(page.getByText("Requests is at the place of Errors.")).toBeInTheDocument();
	await userEvent.keyboard(" ");
	await expect.poll(() => names().slice(0, 2)).toEqual(["Errors", "Requests"]);
	await expect.element(handle).toHaveFocus();
	await button("Save").click();
	await expect.poll(() => kinds(saved(api))?.slice(0, 2)).toEqual(["errors", "requests"]);
});

test("a widget moves by mouse", async () => {
	await customize();
	const from = centre(button("Move Requests").element());
	const to = centre(button("Move Bandwidth out").element());
	// One call for each step: the drag renders between them.
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + 10, y: from.y } }]);
	await userEvent.pointer([{ coords: to }]);
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.poll(() => names().slice(0, 3)).toEqual(["Errors", "Bandwidth out", "Requests"]);
});

test("the other widgets make room during a drag, and Escape puts them back", async () => {
	const { api } = await customize();
	const left = (name: string) => widget(name).element().getBoundingClientRect().left;
	const from = centre(button("Move Requests").element());
	const to = centre(button("Move Bandwidth out").element());
	// One call for each step: the drag renders between them.
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + 10, y: from.y } }]);
	await userEvent.pointer([{ coords: to }]);
	await expect
		.poll(() => left("Errors") < left("Bandwidth out") && left("Bandwidth out") < left("Requests"))
		.toBe(true);
	await userEvent.keyboard("{Escape}");
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.poll(() => left("Requests") < left("Errors") && left("Errors") < left("Bandwidth out")).toBe(true);
	await expect.element(bar()).not.toBeInTheDocument();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

const box = (element: Element) => element.getBoundingClientRect();
const isLeftOf = (left: Element, right: Element) =>
	box(left).right <= box(right).left && box(left).bottom > box(right).top && box(left).top < box(right).bottom;
const wide = (id: string, columns: number) => ({ ...pick(id)[0]!, columns });

test("a tile dropped on the left of the widget below shares its row", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [...pick("errors", "requests"), wide("builds", 7), wide("jobs", 5)]);
	await customize(api);
	const from = centre(button("Move Requests").element());
	const target = box(widget("Builds").element());
	// One call for each step: the drag renders between them.
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + 10, y: from.y } }]);
	await userEvent.pointer([{ coords: { x: target.left + 40, y: target.top + target.height / 2 } }]);
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.poll(() => isLeftOf(widget("Requests").element(), widget("Builds").element())).toBe(true);
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
});

test("a saved widget that starts a row does so on the page and in Customize", async () => {
	const api = dashboardApi();
	const requests = { ...pick("requests")[0]!, startsRow: true };
	api.preferences.dashboards.set("env-1", [...pick("errors"), requests, wide("builds", 7)]);
	await setup("dashboard", desktop, api);
	const tile = page.getByRole("group", { name: /^Requests: / });
	await expect.poll(() => isLeftOf(tile.element(), section("Builds").element())).toBe(true);
	await startCustomizing();
	await expect.poll(() => isLeftOf(widget("Requests").element(), widget("Builds").element())).toBe(true);
	handle("Builds").element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await button("Save").click();
	await expect.poll(() => saved(api)?.map((w) => w.startsRow)).toEqual([false, true, false]);
});

const handle = (name: string) => page.getByRole("slider", { name: `Resize ${name}`, exact: true });

test("a widget is resized with the arrow keys, between 3 and 12 columns", async () => {
	const { api } = await customize();
	const width = () => widget("Builds").element().getBoundingClientRect().width;
	const before = width();
	handle("Builds").element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(handle("Builds")).toHaveAttribute("aria-valuetext", "7 of 12 columns");
	await expect.poll(width).toBeGreaterThan(before);
	handle("Requests").element().focus();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(handle("Requests")).toHaveAttribute("aria-valuenow", "3");
	handle("Deployments").element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(handle("Deployments")).toHaveAttribute("aria-valuenow", "12");
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
	await button("Save").click();
	await expect.poll(() => saved(api)?.find((w) => w.id === "builds")?.columns).toBe(7);
});

test("dragging the corner resizes in whole columns, showing the width, and moves nothing", async () => {
	await customize();
	const corner = handle("Builds");
	corner.element().scrollIntoView({ block: "center", behavior: "instant" });
	const column = corner.element().closest("[data-columns]")!.clientWidth / 12;
	const from = centre(corner.element());
	// One call for each step: the drag renders between them.
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + column * 2.2, y: from.y } }]);
	await expect.element(page.getByText("8 of 12 columns", { exact: true })).toBeVisible();
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.element(corner).toHaveAttribute("aria-valuenow", "8");
	expect(names()).toEqual(DEFAULT_NAMES);
	await expect.element(page.getByText("Picked up", { exact: false })).not.toBeInTheDocument();
});

test("six tiles are as wide in Customize as on the page", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set(
		"env-1",
		Array.from({ length: 6 }, (_, i) => ({ ...pick("allocated")[0]!, id: `allocated-${String(i)}` })),
	);
	await setup("dashboard", desktop, api);
	const tiles = page.getByRole("group", { name: /^Allocated: / });
	await expect.poll(() => tiles.elements()).toHaveLength(6);
	// The sixth tile is a quarter of its own row, the first a fifth of a full one.
	const sixthToFirst = (elements: Element[]) =>
		elements[5]!.getBoundingClientRect().width / elements[0]!.getBoundingClientRect().width;
	expect(sixthToFirst(tiles.elements())).toBeCloseTo(1.25, 1);
	await startCustomizing();
	const cells = page.getByRole("group", { name: / widget$/ });
	await expect.poll(() => cells.elements()).toHaveLength(6);
	expect(sixthToFirst(cells.elements())).toBeCloseTo(1.25, 1);
});

test("the arrow keys carry a tile past a full-width widget and back", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", pick("requests", "deployments", "builds"));
	await customize(api);
	const move = async (arrow: string, places: string[]) => {
		button("Move Requests").element().focus();
		await userEvent.keyboard(" ");
		await expect.element(page.getByText("Picked up Requests.")).toBeInTheDocument();
		for (const place of places) {
			await userEvent.keyboard(arrow);
			await expect.element(page.getByText(`Requests is at the place of ${place}.`)).toBeInTheDocument();
		}
		await userEvent.keyboard(" ");
	};
	await move("{ArrowDown}", ["Deployments", "Builds"]);
	await expect.poll(names).toEqual(["Deployments", "Builds", "Requests"]);
	await move("{ArrowUp}", ["Builds", "Deployments"]);
	await expect.poll(names).toEqual(["Requests", "Deployments", "Builds"]);
});

test("the arrow keys visit each place once while the page scrolls under them", async () => {
	await page.viewport(1280, 420);
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", pick("requests", "deployments", "builds", "jobs"));
	await customize(api);
	button("Move Requests").element().focus();
	await userEvent.keyboard(" ");
	await expect.element(page.getByText("Picked up Requests.")).toBeInTheDocument();
	for (const place of ["Deployments", "Builds"]) {
		await userEvent.keyboard("{ArrowDown}");
		await expect.element(page.getByText(`Requests is at the place of ${place}.`)).toBeInTheDocument();
	}
	await userEvent.keyboard("{ArrowUp}");
	await expect.element(page.getByText("Requests is at the place of Deployments.")).toBeInTheDocument();
	await userEvent.keyboard(" ");
	await expect.poll(names).toEqual(["Deployments", "Requests", "Builds", "Jobs"]);
});

test("a kind is added twice, each widget under its own id", async () => {
	const { api } = await customize();
	await button("Add widget").click();
	const sheet = page.getByRole("dialog", { name: "Add widget", exact: true });
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await expect.element(sheet).toMatchTextContent("3 on the dashboard");
	await userEvent.keyboard("{Escape}");
	await expect.element(bar()).toMatchTextContent("2 unsaved changes");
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
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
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
	await expect.element(bar()).toMatchTextContent("2 unsaved changes");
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
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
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
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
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
		...create(DashboardWidgetSchema, { id: "later", columns: 3 }),
		// Field 30 of the widget's settings, empty.
		$unknown: [{ no: 30, wireType: 2, data: new Uint8Array([0]) }],
	};
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", [later, ...pick("builds")]);
	await customize(api);
	expect(names()).toEqual(["Builds"]);
	handle("Builds").element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(api)!.map((w) => w.id)).toEqual(["later", "builds"]);
	expect(saved(api)![0]!.$unknown).toEqual(later.$unknown);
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
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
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
