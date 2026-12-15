import { beforeEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { field, openGroup, renderResource, renderSettings, save, settingsFixture } from "./settings-fixture";

beforeEach(async () => {
	await page.viewport(1280, 900);
});

const base = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const nav = () => page.getByRole("navigation", { name: "Settings groups", exact: true });
const row = (name: string) => page.getByRole("region", { name, exact: true });
const header = (name: string) => row(name).getByRole("button").first();

test("the menu lists the seven groups and shows one at a time", async () => {
	await renderSettings();
	for (const name of ["Source", "Compute", "Network", "Environment", "Rollout", "General", "Danger zone"])
		await expect.element(nav().getByRole("button", { name: new RegExp(`^${name}`) })).toBeVisible();
	await expect.element(row("Deploy from")).toBeVisible();
	await expect.element(row("Scaling")).not.toBeInTheDocument();
	await openGroup("Compute");
	await expect.element(row("Scaling")).toBeVisible();
	await expect.element(row("Deploy from")).not.toBeInTheDocument();
});

test("a row shows its value when closed and opens and closes from its header", async () => {
	await renderSettings(settingsFixture(), "compute");
	const scaling = row("Scaling");
	await expect.element(scaling.getByRole("switch", { name: "Autoscaling" })).toBeVisible();
	await header("Scaling").click();
	await expect.element(scaling.getByRole("switch", { name: "Autoscaling" })).not.toBeInTheDocument();
	await expect.element(scaling).toMatchTextContent("1 replica per region");
	await header("Scaling").click();
	await expect.element(scaling.getByRole("switch", { name: "Autoscaling" })).toBeVisible();
});

test("a changed row shows an Unsaved tag and its group an amber dot, and the save bar names them", async () => {
	await renderSettings(settingsFixture(), "compute");
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await expect.element(row("Scaling").getByText("Unsaved", { exact: true })).toBeVisible();
	await expect.element(row("Size").getByText("Unsaved", { exact: true })).not.toBeInTheDocument();
	await expect.element(nav().getByRole("img", { name: "Unsaved changes" })).toBeVisible();
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Compute: Scaling", { exact: true })).toBeVisible();
	await openGroup("General");
	await field("Name").fill("Renamed");
	await expect.element(page.getByText("2 unsaved changes", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Compute: Scaling; General: Name", { exact: true })).toBeVisible();
});

test("search filters rows across groups by name, value and group, and says when nothing matches", async () => {
	await renderSettings();
	const find = page.getByRole("textbox", { name: "Find a setting", exact: true });
	await find.fill("per region");
	await expect.element(row("Scaling")).toBeVisible();
	await expect.element(row("Deploy from")).not.toBeInTheDocument();
	await find.fill("rollout");
	await expect.element(row("Restarts and timeout")).toBeVisible();
	await find.fill("delete");
	await expect.element(page.getByRole("region", { name: "Danger zone", exact: true })).toBeVisible();
	await find.fill("zzzz");
	await expect.element(page.getByText("No setting matches.", { exact: true })).toBeVisible();
});

test("?set= opens that row's group with only that row open", async () => {
	const { router } = await renderResource(settingsFixture(), { route: `${base}&tab=settings&set=size` });
	await expect.element(row("Size")).toBeVisible();
	await expect.element(page.getByRole("slider", { name: "CPU", exact: true })).toBeVisible();
	await expect.element(row("Scaling").getByRole("switch", { name: "Autoscaling" })).not.toBeInTheDocument();
	await openGroup("Network");
	expect(new URLSearchParams(router.state.location.search).get("group")).toBe("network");
	expect(new URLSearchParams(router.state.location.search).get("set")).toBeNull();
});

test("the scaling focus and a former #set- link land on their rows", async () => {
	await renderResource(settingsFixture(), { route: `${base}&tab=scaling` });
	await expect.element(page.getByRole("switch", { name: "Autoscaling", exact: true })).toBeVisible();
	await expect.element(page.getByRole("slider", { name: "CPU", exact: true })).not.toBeInTheDocument();
});

test("a former hash link opens the row's group", async () => {
	await renderResource(settingsFixture(), { route: `${base}&tab=settings#set-health` });
	await expect.element(page.getByRole("switch", { name: "Health check", exact: true })).toBeVisible();
});

test("a failed save switches to the group of the first errored section and opens its row", async () => {
	const fixture = settingsFixture();
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			throw new ConnectError("fixture rejected", Code.Unavailable);
		},
	});
	fixture.api.on(ResourceService, { updateResource: () => ({}) });
	await renderSettings(fixture, "env");
	await page.getByRole("textbox", { name: "Trace sampling", exact: true }).fill("50");
	await openGroup("General");
	await save().click();
	await expect.element(row("Observability")).toMatchTextContent("us-ca-1: Fixture rejected.");
	await expect.element(page.getByRole("textbox", { name: "Trace sampling", exact: true })).toBeVisible();
	expect(
		nav()
			.getByRole("button", { name: /^Environment/ })
			.element()
			.getAttribute("aria-current"),
	).toBe("true");
});

test("a failing field in another group takes the user to it when saving", async () => {
	await renderSettings(settingsFixture(), "env");
	await page.getByRole("textbox", { name: "Trace sampling", exact: true }).fill("500");
	await openGroup("General");
	await field("Name").fill("Other");
	await page.getByRole("button", { name: "Save & redeploy", exact: true }).click();
	await expect.element(page.getByText("A whole number from 0 to 100", { exact: true })).toBeVisible();
});

test("a linked row is brought into view", async () => {
	await page.viewport(1280, 500);
	await renderResource(settingsFixture(), { route: `${base}&tab=settings&set=size` });
	await expect.element(row("Size")).toBeInViewport();
});

test("a new link while the settings are open opens and shows its row", async () => {
	await page.viewport(1280, 500);
	const { router } = await renderResource(settingsFixture(), { route: `${base}&tab=settings&set=size` });
	await expect.element(row("Size")).toBeInViewport();
	await router.navigate(`${base}&tab=settings#set-env`);
	await expect.element(row("Variables")).toBeInViewport();
	await expect.element(row("Size")).not.toBeInTheDocument();
	await router.navigate(`${base}&tab=settings&set=health`);
	await expect.element(page.getByRole("switch", { name: "Health check", exact: true })).toBeInViewport();
});
