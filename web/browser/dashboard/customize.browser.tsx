import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService, DeploymentMode } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { DashboardWidgetSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { cleanup } from "vitest-browser-react";

import type { FakeApi } from "../fixture";
import { defaultLayout } from "../widget-defaults";
import { dashboardApi, desktop, setup } from "./dashboard-fixture";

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
const pick = (...ids: string[]) => ids.map((id) => defaultLayout.find((w) => w.id === id)!);

async function customize(api = dashboardApi()) {
	const screen = await setup("dashboard", desktop, api);
	await button("Customize").click();
	await expect.element(button("Add widget")).toBeVisible();
	return { ...screen, api };
}

test("a saved layout is what the next load draws", async () => {
	const { api } = await customize();
	expect(names()).toEqual(DEFAULT_NAMES);
	await button("Remove Errors").click();
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
	await button("Save").click();
	await expect.element(button("Customize")).toBeVisible();
	await expect.element(page.getByRole("group", { name: /^Errors: / })).not.toBeInTheDocument();
	expect(kinds(saved(api))).not.toContain("errors");
	expect(saved(api)).toHaveLength(defaultLayout.length - 1);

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
	await expect.element(button("Customize")).toBeVisible();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("Done leaves a draft with no changes", async () => {
	await customize();
	await expect.element(bar()).not.toBeInTheDocument();
	await button("Done").click();
	await expect.element(button("Customize")).toBeVisible();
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
	const centre = (name: string) => {
		const box = button(name).element().getBoundingClientRect();
		return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
	};
	const from = centre("Move Requests");
	const to = centre("Move Bandwidth out");
	// One call for each step: the drag renders between them.
	await userEvent.pointer([{ keys: "[MouseLeft>]", coords: from }]);
	await userEvent.pointer([{ coords: { x: from.x + 10, y: from.y } }]);
	await userEvent.pointer([{ coords: to }]);
	await userEvent.pointer([{ keys: "[/MouseLeft]" }]);
	await expect.poll(() => names().slice(0, 3)).toEqual(["Errors", "Bandwidth out", "Requests"]);
});

test("a widget is resized by columns, between 3 and 12", async () => {
	const { api } = await customize();
	const width = () => widget("Builds").element().getBoundingClientRect().width;
	const before = width();
	await button("Increase builds width").click();
	await expect.poll(width).toBeGreaterThan(before);
	await expect.element(button("Decrease requests width")).toBeDisabled();
	await expect.element(button("Increase deployments width")).toBeDisabled();
	await button("Save").click();
	await expect.poll(() => saved(api)?.find((w) => w.id === "builds")?.columns).toBe(7);
});

test("a kind is added twice, each widget under its own id", async () => {
	const { api } = await customize();
	await button("Add widget").click();
	const sheet = page.getByRole("dialog", { name: "Add widget", exact: true });
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await sheet.getByRole("button", { name: "Add Deployments", exact: true }).click();
	await expect.element(sheet).toMatchTextContent("3 on the dashboard");
	await expect.element(sheet.getByRole("button", { name: "Add Latency" })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(bar()).toMatchTextContent("2 unsaved changes");
	await expect.element(widget("Deployments 3")).toBeVisible();
	await button("Save").click();
	await expect.element(button("Customize")).toBeVisible();
	const ids = saved(api)!.map((w) => w.id);
	expect(new Set(ids).size).toBe(defaultLayout.length + 2);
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

test("a layout saved elsewhere leaves the draft alone", async () => {
	const { api, queryClient } = await customize();
	await button("Remove Jobs").click();
	api.preferences.dashboards.set("env-1", pick("builds"));
	await queryClient.invalidateQueries();
	await expect.element(bar()).toMatchTextContent(/unsaved changes$/);
	expect(names()).toEqual(DEFAULT_NAMES.filter((name) => name !== "Jobs"));
	await button("Save").click();
	await expect.poll(() => saved(api)).toHaveLength(defaultLayout.length - 1);
});

test("a failed refresh of the workspace keeps the draft", async () => {
	const { api, queryClient } = await customize();
	await button("Remove Jobs").click();
	api.on(WorkspaceService, {
		getWorkspace: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
	});
	await queryClient.invalidateQueries();
	await button("Remove Builds").click();
	await expect.element(bar()).toMatchTextContent("2 unsaved changes");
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
	await button("Increase builds width").click();
	await button("Save").click();
	await expect.element(button("Customize")).toBeVisible();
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
	await expect.element(button("Customize")).toBeVisible();
	await expect.element(section("Jobs")).toBeVisible();
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("switching environment leaves Customize", async () => {
	const { router } = await customize(twoEnvironments());
	await router.navigate("/org/org-1/wks/wks-1?env=staging");
	await expect.element(button("Customize")).toBeVisible();
	await expect.element(button("Add widget")).not.toBeInTheDocument();
});

test("reset returns to the default layout", async () => {
	const api = dashboardApi();
	api.preferences.dashboards.set("env-1", pick("builds"));
	await customize(api);
	await button("Reset to default").click();
	await button("Reset layout").click();
	await expect.element(section("Deployments")).toBeVisible();
	await expect.element(button("Customize")).toBeVisible();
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
	await button("Customize").click();
	await button("Add widget").click();
	await button("Add Requests").click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("group", { name: "Time range" })).toBeVisible();
});

test("a self-hosted installation neither draws nor offers Spend, and keeps it", async () => {
	const api = dashboardApi().on(ConfigService, {
		getConfig: () => ({ deploymentMode: DeploymentMode.UNSPECIFIED }),
	});
	await customize(api);
	await expect.element(widget("Spend")).not.toBeInTheDocument();
	await button("Add widget").click();
	await expect.element(button("Add Requests")).toBeVisible();
	await expect.element(button("Add Spend")).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await button("Remove Jobs").click();
	await button("Save").click();
	await expect.poll(() => kinds(saved(api))).toContain("spend");
});

test("a hosted installation moves and removes Spend like any tile", async () => {
	const api = dashboardApi().on(ConfigService, {
		getConfig: () => ({ deploymentMode: DeploymentMode.MULTI_TENANT }),
	});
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
	await expect.element(button("Customize")).not.toBeInTheDocument();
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
