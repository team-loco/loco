import { clone, create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { DeploymentSchema, DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import {
	EnvironmentStatusSchema,
	RegionTargetSchema,
	ResourceService,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { openGroup } from "../fixture";
import { EAST, WEST, discard, field, renderSettings, save, saveAndWait, settingsFixture } from "./settings-fixture";

/** A service whose status names the deployment each region runs. */
function runningFixture(regions: string[]) {
	const fixture = settingsFixture({ regions });
	const { api, state } = fixture;
	const current = (region: string) => {
		const deployment = state.deployments.find((d) => d.placements.some((p) => p.region === region));
		if (deployment?.spec?.spec.case !== "service") throw new Error(`Nothing runs in ${region}`);
		return { deployment, service: deployment.spec.spec.value };
	};
	api
		.on(ResourceService, {
			getResource: () => ({
				resource: {
					...state.resource,
					environmentStatuses: [
						create(EnvironmentStatusSchema, {
							environmentId: "env-1",
							environmentSlug: "production",
							regions: regions.map((region) => ({ region, deploymentId: current(region).deployment.id })),
						}),
					],
				},
			}),
		})
		.on(DeploymentService, {
			getDeployment: ({ deploymentId }) => ({ deployment: state.deployments.find((d) => d.id === deploymentId) }),
		});
	return { ...fixture, current };
}

const sent = (fixture: ReturnType<typeof settingsFixture>) =>
	fixture.api.requests(DeploymentService, "createDeployment");

const sentService = (fixture: ReturnType<typeof settingsFixture>, index: number) => {
	const spec = sent(fixture)[index]?.spec?.spec;
	if (spec?.case !== "service") throw new Error("Expected a service deployment");
	return spec.value;
};

test("variables a cancelled deployment saved stay out of a port save and roll out with a variable save", async () => {
	const fixture = settingsFixture();
	const stored = { LOG_LEVEL: "info", FEATURE: "on" };
	fixture.state.resource.environments[0]!.run = create(RunSettingsSchema, { env: stored });
	fixture.api.on(ResourceService, { getResourceEnv: () => ({ env: stored }) });
	await renderSettings(fixture, "network");
	await field("Port").fill("9090");
	await saveAndWait();
	expect(sentService(fixture, 0).env).toEqual({ LOG_LEVEL: "info" });
	expect(sent(fixture)[0]).toMatchObject({ baseDeploymentId: `dep-${WEST}`, saveMask: { paths: ["port"] } });
	await openGroup("Environment");
	await page.getByRole("textbox", { name: "Value of LOG_LEVEL", exact: true }).fill("debug");
	await save().click();
	await expect.poll(() => sent(fixture)).toHaveLength(2);
	expect(sentService(fixture, 1).env).toEqual({ LOG_LEVEL: "debug", FEATURE: "on" });
	expect(sent(fixture)[1]?.saveMask?.paths).toEqual(["env"]);
});

test("a deployment someone else makes before the save stays, and the edit waits for another save", async () => {
	const fixture = runningFixture([WEST]);
	const { api, state, current } = fixture;
	const theirs = clone(DeploymentSchema, current(WEST).deployment);
	theirs.id = "dep-theirs";
	if (theirs.spec?.spec.case !== "service") throw new Error("Missing service");
	theirs.spec.spec.value.env = { LOG_LEVEL: "info", FEATURE: "on" };
	// Their deployment lands while this page's request is on its way.
	api.on(DeploymentService, {
		createDeployment: ({ baseDeploymentId }) => {
			state.deployments = [theirs];
			if (baseDeploymentId !== theirs.id) throw new ConnectError("replaced", Code.FailedPrecondition);
			return { deploymentId: "dep-mine" };
		},
	});
	await renderSettings(fixture, "network");
	await field("Port").fill("9090");
	await save().click();
	await expect.element(page.getByText("Public Shop changed since you opened it", { exact: true })).toBeVisible();
	await expect.element(field("Port")).toHaveValue("9090");
	await saveAndWait();
	expect(sentService(fixture, 1)).toMatchObject({ port: 9090, env: { LOG_LEVEL: "info", FEATURE: "on" } });
});

for (const [failed, saved] of [
	[WEST, EAST],
	[EAST, WEST],
] as const) {
	test(`a save that fails only in ${failed} keeps the edit and sends it there again`, async () => {
		const fixture = runningFixture([WEST, EAST]);
		fixture.state.failing.add(failed);
		await renderSettings(fixture, "network");
		await field("Port").fill("9090");
		await save().click();
		await expect.element(page.getByText(`${failed}: Region down.`).first()).toBeVisible();
		await expect.element(field("Port")).toHaveValue("9090");
		expect([fixture.current(saved).service.port, fixture.current(failed).service.port]).toEqual([9090, 8080]);
		fixture.state.failing.clear();
		await saveAndWait();
		expect(sent(fixture).map((request) => request.regions)).toEqual([[WEST], [EAST], [failed]]);
		expect(fixture.current(failed).service.port).toBe(9090);
	});
}

test("saving again after a lost reply repeats the same deployment request", async () => {
	const fixture = settingsFixture();
	fixture.api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-late" }) });
	fixture.api.loseReplies(DeploymentService, "createDeployment");
	await renderSettings(fixture, "network");
	await field("Port").fill("9090");
	await save().click();
	await expect.element(page.getByText("Some changes to Public Shop were not saved")).toBeVisible();
	await expect.element(discard()).toBeEnabled();
	await saveAndWait();
	const [first, second] = sent(fixture);
	expect(first?.idempotencyKey).not.toBe("");
	expect(second).toEqual(first);
});

test("more replicas leave each region's size as it is", async () => {
	const fixture = settingsFixture({ regions: [WEST, EAST] });
	const service = fixture.state.resource.environments[0]!.spec!.spec;
	if (service.case !== "service") throw new Error("Missing service");
	const sizes = { [WEST]: { cpu: "100m", memory: "128Mi" }, [EAST]: { cpu: "2", memory: "1Gi" } };
	for (const [region, size] of Object.entries(sizes))
		service.value.regions[region] = create(RegionTargetSchema, { enabled: true, ...size });
	fixture.api.on(ResourceService, { updateResource: () => ({}) });
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await save().click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const targets = fixture.api.requests(ResourceService, "updateResource")[0]?.regions?.targets;
	for (const [region, size] of Object.entries(sizes))
		expect(targets?.[region]).toMatchObject({ ...size, minReplicas: 2, maxReplicas: 2 });
});
