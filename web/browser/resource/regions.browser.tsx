import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { RegionAvailability, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { openGroup } from "../fixture";
import { renderResource, settingsFixture, EAST, WEST } from "../settings/settings-fixture";

function regionsFixture() {
	const fixture = settingsFixture({ publicAccess: true });
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [WEST, EAST].map((region) => ({
				region,
				healthStatus: "healthy",
				availability: RegionAvailability.AVAILABLE,
			})),
		}),
	});
	return fixture;
}
const toggle = (region: string) => page.getByRole("button", { name: `Run in ${region}`, exact: true });

test("the last region remains keyboard reachable and cannot be removed until another is selected", async () => {
	await renderResource(regionsFixture(), { group: "compute" });
	await expect.element(toggle(EAST)).toBeEnabled();
	await expect.element(toggle(WEST)).toHaveAttribute("aria-disabled", "true");
	await expect.element(toggle(WEST)).toHaveAttribute("title", "A resource needs at least one region");
	toggle(WEST).element().focus();
	await userEvent.keyboard("{Shift>}{Tab}{/Shift}{Tab}");
	await expect.element(toggle(WEST)).toHaveFocus();
	await userEvent.keyboard(" ");
	await expect.element(toggle(WEST)).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).not.toBeInTheDocument();
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	toggle(EAST).element().focus();
	await userEvent.keyboard(" ");
	await expect.element(toggle(EAST)).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByRole("region", { name: "Regions", exact: true })).toMatchTextContent("Will be added");
	await expect.element(toggle(WEST)).not.toHaveAttribute("aria-disabled");
});

test("a region change mixed with an image edit explains the conflict and sends no mutation", async () => {
	const fixture = regionsFixture();
	await renderResource(fixture, { group: "compute" });
	await toggle(EAST).click();
	await openGroup("Source");
	await page.getByRole("textbox", { name: "Tag or digest", exact: true }).fill("next");
	await page.getByRole("button", { name: "Save & redeploy", exact: true }).click();
	await expect
		.element(page.getByText("Save region, size and scaling changes separately", { exact: false }))
		.toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await page.getByRole("button", { name: "Discard", exact: true }).click();
	await expect.element(toggle(EAST)).toHaveAttribute("aria-pressed", "false");
});

test("a region with no cluster explains its unavailability", async () => {
	const fixture = regionsFixture();
	fixture.api.on(ResourceService, {
		listRegions: () => ({ regions: [{ region: EAST, availability: RegionAvailability.AVAILABLE }] }),
	});
	await renderResource(fixture, { group: "compute" });
	await expect.element(toggle(WEST)).toMatchTextContent("No cluster in this region");
});

test("managed resources explain why region edits are disabled", async () => {
	const fixture = regionsFixture();
	fixture.state.resource.partial = "app";
	await renderResource(fixture, { group: "compute" });
	await expect
		.element(page.getByRole("note").filter({ hasText: "Managed by loco.yaml. Change settings" }))
		.toBeVisible();
	await expect.element(toggle(EAST)).toBeDisabled();
});

test("never-deployed resources explain why region edits are disabled", async () => {
	const fixture = regionsFixture();
	fixture.state.deployments = [];
	fixture.state.resource.environmentStatuses = [];
	await renderResource(fixture, { group: "compute" });
	await expect
		.element(page.getByText("Deploy this resource before adding regions", { exact: false }).first())
		.toBeVisible();
	await expect.element(toggle(EAST)).toBeDisabled();
});
