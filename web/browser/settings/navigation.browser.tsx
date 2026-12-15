import { beforeEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { field, renderResource, settingsFixture } from "./settings-fixture";

beforeEach(async () => {
	await page.viewport(1280, 900);
});

const base = "/org/org-1/wks/ws-1/resource/res-1?env=production";

test("header controls follow browser history and invalid query state is normalized", async () => {
	const { router } = await renderResource(settingsFixture(), { route: base });
	const settings = page.getByRole("button", { name: "Resource settings", exact: true });
	const overview = page.getByRole("button", { name: "Overview", exact: true });
	await settings.click();
	await expect.element(overview).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("tab")).toBe("settings");
	window.history.back();
	await expect.element(overview).not.toBeInTheDocument();
	window.history.forward();
	await expect.element(overview).toBeVisible();
	await overview.click();
	await expect.element(overview).not.toBeInTheDocument();
	window.history.back();
	await expect.element(overview).toBeVisible();
	await router.navigate(`${base}&range=zzz&tab=nope`);
	await expect.element(settings).toBeVisible();
	await expect.poll(() => router.state.location.search).toBe("?env=production");
});

test("off-step size values retain their exact labels and nearest slider positions", async () => {
	const fixture = settingsFixture();
	for (const deployment of fixture.state.deployments) {
		if (deployment.spec?.spec.case !== "service") throw new Error("Missing service");
		Object.assign(deployment.spec.spec.value.regions["us-ca-1"]!, { cpu: "256m", memory: "64Mi" });
	}
	await renderResource(fixture, { group: "compute" });
	await expect
		.element(page.getByRole("slider", { name: "CPU", exact: true }))
		.toHaveAttribute("aria-valuetext", "0.256 vCPU");
	await expect
		.element(page.getByRole("slider", { name: "Memory", exact: true }))
		.toHaveAttribute("aria-valuetext", "64 Mi");
	await expect.element(page.getByRole("slider", { name: "CPU", exact: true })).toHaveAttribute("aria-valuenow", "2");
	await expect.element(page.getByRole("slider", { name: "Memory", exact: true })).toHaveAttribute("aria-valuenow", "0");
});

test("dirty settings block leaving and browser Back, preserve edits between tabs, and discard on leaving", async () => {
	const { router } = await renderResource(settingsFixture(), { shell: true });
	const dashboard = page.getByRole("link", { name: "Dashboard", exact: true });
	const guard = page.getByRole("alertdialog", { name: "Discard unsaved changes?" });
	await dashboard.click();
	await expect.element(page.getByRole("heading", { name: "Dashboard destination" })).toBeVisible();
	await expect.element(guard).not.toBeInTheDocument();
	await router.navigate(`${base}&tab=settings&group=network`);
	await field("Path").fill("/ready");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Network: Health check", { exact: true })).toBeVisible();
	await field("Interval").fill("45");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
	await field("Interval").fill("30");
	await dashboard.click();
	await expect.element(guard).toMatchTextContent("settings of Public Shop are not saved");
	await guard.getByRole("button", { name: "Keep editing", exact: true }).click();
	await expect.element(field("Path")).toHaveValue("/ready");
	const overview = page.getByRole("button", { name: "Overview", exact: true });
	await overview.click();
	await expect.element(overview).not.toBeInTheDocument();
	window.history.back();
	await expect.element(overview).toBeVisible();
	await expect.element(field("Path")).toHaveValue("/ready");
	await expect.element(guard).not.toBeInTheDocument();
	// This history entry leaves the resource, unlike changing tabs.
	await router.navigate("/org/org-1/wks/ws-1");
	await guard.getByRole("button", { name: "Keep editing", exact: true }).click();
	await expect.element(guard).not.toBeInTheDocument();
	await router.navigate(-1);
	await expect.element(guard).toBeVisible();
	await guard.getByRole("button", { name: "Keep editing", exact: true }).click();
	await expect.element(guard).not.toBeInTheDocument();
	await dashboard.click();
	await guard.getByRole("button", { name: "Discard changes", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "Dashboard destination" })).toBeVisible();
	await router.navigate(`${base}&tab=settings&group=network`);
	await expect.element(field("Path")).toHaveValue("/server");
	await expect.element(page.getByText(/unsaved change/)).not.toBeInTheDocument();
});
