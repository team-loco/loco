import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { RegionTargetSchema, ResourceService, RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";
import { WEST, discard, field, renderSettings, settingsFixture } from "./settings-fixture";

/** A service with stored settings and nothing deployed. */
function storedFixture() {
	const fixture = settingsFixture({ deployed: false });
	const environment = fixture.state.resource.environments[0];
	const service = environment?.spec?.spec;
	if (environment === undefined || service?.case !== "service") throw new Error("Missing environment fixture");
	service.value.regions = { [WEST]: create(RegionTargetSchema, { enabled: true, cpu: "100m", memory: "128Mi" }) };
	const image = "registry.example.com/echo:1";
	environment.run = create(RunSettingsSchema, { build: { type: "image", image }, env: { LOG_LEVEL: "info" } });
	environment.runRevision = 3n;
	fixture.api.on(ResourceService, {
		updateResource: ({ run }) => {
			environment.run = run;
			return {};
		},
	});
	return fixture;
}

test("a changed image saves for the next deployment", async () => {
	const { api } = await renderSettings(storedFixture());
	await expect.element(field("Repository")).toHaveValue("registry.example.com/echo");
	await expect.element(field("Tag or digest")).toHaveValue("1");
	await field("Tag or digest").fill("2");
	await page.getByRole("button", { name: /^Save/ }).click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")[0]).toMatchObject({
		runRevision: 3n,
		run: { build: { type: "image", image: "registry.example.com/echo:2" }, env: { LOG_LEVEL: "info" } },
	});
	await expect.element(field("Tag or digest")).toHaveValue("2");
});

test("the stored port shows and waits for a deployment to change", async () => {
	await renderSettings(storedFixture(), "network");
	await expect.element(field("Port")).toHaveValue("8080");
	await expect.element(field("Port")).toBeDisabled();
	await expect.element(page.getByText("The port can be changed once the service is deployed.")).toBeVisible();
});

test("the observability settings wait for a deployment to change", async () => {
	await renderSettings(storedFixture(), "env");
	await expect.element(field("Trace sampling")).toBeDisabled();
	await expect.element(page.getByRole("switch", { name: "Configure SDK environment" })).toBeDisabled();
	await expect
		.element(page.getByText("The observability settings can be changed once the service is deployed."))
		.toBeVisible();
});
