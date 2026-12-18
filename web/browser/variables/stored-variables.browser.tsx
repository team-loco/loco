import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { RegionTargetSchema, ResourceService, RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";
import { WEST, discard, renderResource, settingsFixture } from "../settings/settings-fixture";

const value = (name: string) => page.getByLabelText(`Value of ${name}`, { exact: true });
const variables = () => page.getByRole("region", { name: /^Variables/ });
const STORED_IMAGE = "registry.example.com/echo:1@sha256:" + "b".repeat(64);

/** A service with stored run settings in Production and nothing running there. */
function storedFixture() {
	const fixture = settingsFixture({ deployed: false });
	const configuration = fixture.state.resource.environments[0];
	if (configuration === undefined) throw new Error("Missing configuration");
	configuration.runRevision = 4n;
	const spec = configuration.spec?.spec;
	if (spec?.case !== "service") throw new Error("Missing service settings");
	spec.value.regions = { [WEST]: create(RegionTargetSchema, { enabled: true, cpu: "100m", memory: "128Mi" }) };
	configuration.run = create(RunSettingsSchema, {
		build: { type: "image", image: STORED_IMAGE },
		env: { LOG_LEVEL: "info" },
		command: ["/serve"],
		args: ["--port", "8080"],
	});
	fixture.api.on(ResourceService, {
		getResourceEnv: () => ({ env: configuration.run?.env ?? {} }),
		updateResource: (request) => ({ resourceId: request.resourceId }),
	});
	return fixture;
}

test("variables of a service that runs nowhere save as its stored settings without a deploy", async () => {
	const fixture = storedFixture();
	await renderResource(fixture, { group: "env" });

	await expect.element(value("LOG_LEVEL")).toHaveValue("info");
	await value("LOG_LEVEL").fill("debug");
	await variables().getByRole("button", { name: "Add", exact: true }).click();
	await page.getByLabelText("Name of new variable", { exact: true }).fill("FEATURE");
	await value("FEATURE").fill("on");
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(discard()).not.toBeInTheDocument();

	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	const [saved] = fixture.api.requests(ResourceService, "updateResource");
	expect(saved).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
		runRevision: 4n,
		run: { env: { LOG_LEVEL: "debug", FEATURE: "on" }, command: ["/serve"], args: ["--port", "8080"] },
	});
	expect(saved?.run?.build).toBeUndefined();
});

test("a service that runs nowhere deploys its stored settings", async () => {
	const fixture = storedFixture();
	await renderResource(fixture, { route: "/org/org-1/wks/ws-1/resource/res-1?env=production" });

	await page.getByRole("button", { name: "Deploy", exact: true }).click();
	await expect.element(page.getByText("Deploying the saved settings", { exact: true })).toBeVisible();
	const [request] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(request).toMatchObject({ resourceId: "res-1", environmentId: "env-1" });
	expect(request?.spec).toBeUndefined();
	expect(request?.idempotencyKey).not.toBe("");
});

test("a service with nothing stored to run offers no deploy of its settings", async () => {
	const fixture = settingsFixture({ deployed: false });
	await renderResource(fixture, { route: "/org/org-1/wks/ws-1/resource/res-1?env=production" });

	await expect.element(page.getByRole("tab", { name: "Deployments", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploy", exact: true })).not.toBeInTheDocument();
});
