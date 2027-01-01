import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { DeploymentService, ObservabilityConfigSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { VolumeMountSchema } from "@gen/loco/deployment/v1/volume_pb";
import { RegionTargetSchema, ResourceService, RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";
import { WEST, addTo, discard, field, renderSettings, settingsFixture } from "./settings-fixture";

const IMAGE = "registry.example.com/echo";

/** A service with stored settings and nothing deployed. */
function storedFixture({ refused = false } = {}) {
	const fixture = settingsFixture({ deployed: false });
	const environment = fixture.state.resource.environments[0];
	const service = environment?.spec?.spec;
	if (environment === undefined || service?.case !== "service") throw new Error("Missing environment fixture");
	service.value.regions = {
		[WEST]: create(RegionTargetSchema, {
			enabled: true,
			cpu: "100m",
			memory: "128Mi",
			minReplicas: 2,
		}),
	};
	service.value.observability = create(ObservabilityConfigSchema, {
		injectOtel: false,
		traceSampling: 25,
	});
	environment.run = create(RunSettingsSchema, {
		build: { type: "image", image: `${IMAGE}:1` },
		env: { LOG_LEVEL: "info" },
	});
	environment.runRevision = 3n;
	fixture.api.on(ResourceService, {
		updateResource: ({ run, regions }) => {
			if (refused) throw new ConnectError("image not found", Code.InvalidArgument);
			if (run !== undefined) environment.run = run;
			if (regions !== undefined) service.value.regions = regions.targets;
			return {};
		},
	});
	return fixture;
}

const saveChanges = async () => {
	await page.getByRole("button", { name: /^Save/ }).click();
};

test("a changed image saves for the next deployment", async () => {
	const { api } = await renderSettings(storedFixture());
	await expect.element(field("Repository")).toHaveValue(IMAGE);
	await expect.element(field("Tag or digest")).toHaveValue("1");
	await field("Tag or digest").fill("2");
	await saveChanges();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")[0]).toMatchObject({
		runRevision: 3n,
		run: {
			build: { type: "image", image: `${IMAGE}:2` },
			env: { LOG_LEVEL: "info" },
		},
	});
	await expect.element(field("Tag or digest")).toHaveValue("2");
});

test("an image the API refuses stays in the form", async () => {
	await renderSettings(storedFixture({ refused: true }));
	await field("Tag or digest").fill("2");
	await saveChanges();
	await expect.element(page.getByRole("status")).toMatchTextContent("were not saved");
	await expect.element(field("Tag or digest")).toHaveValue("2");
	await expect.element(discard()).toBeVisible();
});

test("the image, the command and the variables save in one request", async () => {
	const { api } = await renderSettings(storedFixture());
	await field("Tag or digest").fill("2");
	await addTo("Arguments").click();
	await field("Arguments 1").fill("--quiet");
	await page.getByRole("button", { name: "Environment", exact: true }).click();
	await page.getByLabelText("Value of LOG_LEVEL", { exact: true }).fill("debug");
	await saveChanges();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")[0]?.run).toMatchObject({
		build: { type: "image", image: `${IMAGE}:2` },
		env: { LOG_LEVEL: "debug" },
		args: ["--quiet"],
	});
});

test("saving variables keeps the attached volume", async () => {
	const fixture = storedFixture();
	const environment = fixture.state.resource.environments[0]!;
	environment.run!.volume = create(VolumeMountSchema, {
		volumeId: "res-vol",
		path: "/data",
		user: 999n,
	});
	const { api } = await renderSettings(fixture);
	await page.getByRole("button", { name: "Environment", exact: true }).click();
	await page.getByLabelText("Value of LOG_LEVEL", { exact: true }).fill("debug");
	await saveChanges();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(api.requests(ResourceService, "updateResource")[0]?.run).toMatchObject({
		env: { LOG_LEVEL: "debug" },
		volume: { volumeId: "res-vol", path: "/data", user: 999n },
	});
});

test("a changed size saves for the next deployment and rolls nothing out", async () => {
	const { api } = await renderSettings(storedFixture(), "compute");
	const cpu = page.getByRole("slider", { name: "CPU", exact: true });
	await expect.element(cpu).toHaveAttribute("aria-valuetext", "0.1 vCPU");
	cpu.element().focus();
	await userEvent.keyboard("{ArrowRight}{ArrowRight}");
	await expect.element(cpu).toHaveAttribute("aria-valuetext", "0.5 vCPU");
	await saveChanges();
	await expect.element(page.getByRole("status")).toMatchTextContent("No redeploy needed.");
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")[0]?.regions?.targets).toMatchObject({
		[WEST]: { enabled: true, cpu: "500m", memory: "128Mi", minReplicas: 2 },
	});
	await expect.element(cpu).toHaveAttribute("aria-valuetext", "0.5 vCPU");
});

test("the stored port shows and waits for a deployment to change", async () => {
	await renderSettings(storedFixture(), "network");
	await expect.element(field("Port")).toHaveValue("8080");
	await expect.element(field("Port")).toBeDisabled();
	await expect.element(page.getByText("The port can be changed once the service is deployed.")).toBeVisible();
});

test("the stored observability settings show and wait for a deployment to change", async () => {
	await renderSettings(storedFixture(), "env");
	const inject = page.getByRole("switch", {
		name: "Configure SDK environment",
	});
	await expect.element(field("Trace sampling")).toHaveValue("25");
	await expect.element(field("Trace sampling")).toBeDisabled();
	await expect.element(inject).not.toBeChecked();
	await expect.element(inject).toBeDisabled();
	await expect
		.element(page.getByText("The observability settings can be changed once the service is deployed."))
		.toBeVisible();
});
