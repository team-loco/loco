import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { DeploymentSchema, DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import {
	RegionAvailability,
	RegionTargetSchema,
	ResourceService,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { EAST, WEST, discard, openGroup, renderResource, settingsFixture } from "../settings/settings-fixture";

const value = (name: string) => page.getByLabelText(`Value of ${name}`, { exact: true });
const variables = () => page.getByRole("region", { name: /^Variables/ });
const saveButton = () => page.getByRole("button", { name: "Save", exact: true });
const STORED_IMAGE = "registry.example.com/echo:1@sha256:" + "b".repeat(64);
const OVERVIEW = "/org/org-1/wks/ws-1/resource/res-1?env=production";

/** A service with stored run settings in Production and nothing running there; a save moves its run revision. */
function storedFixture({ fail }: { fail?: () => never } = {}) {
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
		updateResource: (request) => {
			fail?.();
			if (request.run !== undefined) {
				configuration.run = create(RunSettingsSchema, { ...request.run, build: configuration.run?.build });
				configuration.runRevision += 1n;
			}
			return { resourceId: request.resourceId };
		},
	});
	return { fixture, configuration };
}

test("variables of a service that runs nowhere save as its stored settings, twice, without a deploy", async () => {
	const { fixture } = storedFixture();
	await renderResource(fixture, { group: "env" });

	await expect.element(value("LOG_LEVEL")).toHaveValue("info");
	await value("LOG_LEVEL").fill("debug");
	await variables().getByRole("button", { name: "Add", exact: true }).click();
	await page.getByLabelText("Name of new variable", { exact: true }).fill("FEATURE");
	await value("FEATURE").fill("on");
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).not.toBeInTheDocument();
	await saveButton().click();
	await expect.element(discard()).not.toBeInTheDocument();

	await value("LOG_LEVEL").fill("warn");
	await saveButton().click();
	await expect.element(discard()).not.toBeInTheDocument();

	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	const [first, second] = fixture.api.requests(ResourceService, "updateResource");
	expect(first).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
		runRevision: 4n,
		run: { env: { LOG_LEVEL: "debug", FEATURE: "on" }, command: ["/serve"], args: ["--port", "8080"] },
	});
	expect(first?.run?.build).toBeUndefined();
	expect(second).toMatchObject({ runRevision: 5n, run: { env: { LOG_LEVEL: "warn", FEATURE: "on" } } });
});

test("a failed save of stored variables keeps the edits", async () => {
	const { fixture } = storedFixture({
		fail: () => {
			throw new ConnectError("database unavailable", Code.Unavailable);
		},
	});
	await renderResource(fixture, { group: "env" });

	await value("LOG_LEVEL").fill("debug");
	await saveButton().click();
	await expect.element(page.getByText("Some changes to Public Shop were not saved", { exact: true })).toBeVisible();
	await expect.element(value("LOG_LEVEL")).toHaveValue("debug");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
});

test("stored variables changed since the page opened keep the edits and say so", async () => {
	const { fixture, configuration } = storedFixture({
		fail: () => {
			configuration.runRevision = 9n;
			throw new ConnectError("the resource's run settings changed since they were loaded", Code.FailedPrecondition);
		},
	});
	await renderResource(fixture, { group: "env" });

	await value("LOG_LEVEL").fill("debug");
	await saveButton().click();
	await expect.element(page.getByText("Public Shop changed since you opened it", { exact: true })).toBeVisible();
	await expect.element(value("LOG_LEVEL")).toHaveValue("debug");
	await expect.element(page.getByText("1 unsaved change", { exact: true })).toBeVisible();
});

test("variables of a running service save with a redeploy", async () => {
	const fixture = settingsFixture();
	await renderResource(fixture, { group: "env" });

	await value("LOG_LEVEL").fill("debug");
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).toBeVisible();
});

test("variables of a resource loco.yaml manages stay read-only where nothing runs", async () => {
	const { fixture } = storedFixture();
	fixture.state.resource.partial = "web";
	await renderResource(fixture, { group: "env" });

	await expect.element(value("LOG_LEVEL")).toHaveAttribute("readonly");
	await expect.element(variables().getByRole("button", { name: "Add", exact: true })).not.toBeInTheDocument();
});

test("a service that runs nowhere deploys its stored settings once, from its empty state", async () => {
	const { fixture } = storedFixture();
	await renderResource(fixture, { route: OVERVIEW });

	await expect.element(page.getByText("saved settings, or run", { exact: false })).toBeVisible();
	await expect.element(page.getByText("to create the first deployment of", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Deploy", exact: true })).toHaveLength(1);
	await page.getByRole("button", { name: "Deploy", exact: true }).click();
	await expect.element(page.getByText("Deploying the saved settings", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploying", exact: true })).toBeDisabled();
	const [request] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(request).toMatchObject({ resourceId: "res-1", environmentId: "env-1" });
	expect(request?.spec).toBeUndefined();
	expect(request?.idempotencyKey).not.toBe("");
});

test("a first rollout on its way leaves the stored settings' Deploy disabled", async () => {
	const { fixture } = storedFixture();
	fixture.state.deployments = [
		create(DeploymentSchema, {
			id: "dep-first",
			resourceId: "res-1",
			environmentId: "env-1",
			status: DeploymentStatus.BUILDING,
			placements: [{ region: WEST, live: false }],
		}),
	];
	await renderResource(fixture, { route: OVERVIEW });

	await expect.element(page.getByRole("button", { name: "Deploying", exact: true })).toBeDisabled();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a read-only viewer gets no deploy of the stored settings", async () => {
	const { fixture } = storedFixture();
	await renderResource(fixture, { route: OVERVIEW, scope: Scope.READ });

	await expect.element(page.getByText("saved settings, or run", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploy", exact: true })).not.toBeInTheDocument();
});

test("a service with nothing stored to run offers no deploy of its settings", async () => {
	const fixture = settingsFixture({ deployed: false });
	await renderResource(fixture, { route: OVERVIEW });

	await expect.element(page.getByText("to create the first deployment of", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Deploy", exact: true })).not.toBeInTheDocument();
});

test("variables and regions save separately", async () => {
	const { fixture } = storedFixture();
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [WEST, EAST].map((region) => ({
				region,
				healthStatus: "healthy",
				availability: RegionAvailability.AVAILABLE,
			})),
		}),
	});
	await renderResource(fixture, { group: "compute" });

	await page.getByRole("button", { name: `Run in ${EAST}`, exact: true }).click();
	await openGroup("Environment");
	await value("LOG_LEVEL").fill("debug");
	await saveButton().click();
	await expect
		.element(page.getByText("Save variables and region, size and scaling changes separately", { exact: true }))
		.toBeVisible();
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});
