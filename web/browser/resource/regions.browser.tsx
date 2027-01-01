import { DeploymentService, FailurePolicySchema } from "@gen/loco/deployment/v1/deployment_pb";
import { create, equals } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { RegionAvailability, RegionTargetSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { openGroup } from "../fixture";
import { discard, field, renderResource, settingsFixture, DEFAULTS, EAST, WEST } from "../settings/settings-fixture";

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

function neverDeployedFixture() {
	const fixture = regionsFixture();
	fixture.state.deployments = [];
	fixture.state.resource.environmentStatuses = [];
	const [configuration] = fixture.state.resource.environments;
	if (configuration?.spec?.spec.case !== "service") throw new Error("the fixture configures a service");
	configuration.revision = 7n;
	configuration.spec.spec.value.regions = {
		[WEST]: create(RegionTargetSchema, { enabled: true, cpu: "250m", memory: "256Mi", minReplicas: 2, maxReplicas: 2 }),
	};
	fixture.api.on(ResourceService, { updateResource: () => ({}) });
	return fixture;
}

test("a never-deployed resource saves an added region with the saved region's size and the loaded revision", async () => {
	const fixture = neverDeployedFixture();
	await renderResource(fixture, { group: "compute" });
	await expect.element(page.getByText("The next deploy runs in these regions", { exact: false }).first()).toBeVisible();
	await toggle(EAST).click();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const [request] = fixture.api.requests(ResourceService, "updateResource");
	expect(request?.revision).toBe(7n);
	const targets = request?.regions?.targets ?? {};
	expect(Object.keys(targets).toSorted()).toEqual([WEST, EAST].toSorted());
	for (const target of Object.values(targets))
		expect([target.enabled, target.cpu, target.memory, target.minReplicas]).toEqual([true, "250m", "256Mi", 2]);
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("regions and the failure policy save in one click, and a policy that failed saves on the next one", async () => {
	const fixture = neverDeployedFixture();
	const configuration = fixture.state.resource.environments[0]!;
	let down = true;
	fixture.api.on(ResourceService, {
		updateResource: ({ regions, revision, failurePolicy, baseFailurePolicy }) => {
			if (regions !== undefined) {
				if (revision !== configuration.revision) throw new ConnectError("regions moved", Code.FailedPrecondition);
				if (configuration.spec?.spec.case === "service") configuration.spec.spec.value.regions = regions.targets;
			}
			if (failurePolicy !== undefined) {
				if (down) throw new ConnectError("down", Code.Unavailable);
				if (!equals(FailurePolicySchema, baseFailurePolicy!, configuration.failurePolicy!))
					throw new ConnectError("policy moved", Code.FailedPrecondition);
				configuration.failurePolicy = failurePolicy;
			}
			configuration.revision += 1n;
			return {};
		},
	});
	await renderResource(fixture, { group: "compute" });
	await toggle(EAST).click();
	await openGroup("Rollout");
	await field("Deploy timeout").fill("600");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await save.click();
	await expect.element(page.getByText("Some changes to Public Shop were not saved", { exact: true })).toBeVisible();
	await expect.element(field("Deploy timeout")).toHaveValue("600");
	down = false;
	await save.click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(configuration.failurePolicy?.deployTimeoutSeconds).toBe(600);
	const requests = fixture.api.requests(ResourceService, "updateResource");
	expect(requests.map((request) => [request.regions !== undefined, request.failurePolicy !== undefined])).toEqual([
		[true, false],
		[false, true],
		[false, true],
	]);
});

test("after every region is cleared, a region turned on takes the service defaults", async () => {
	const fixture = neverDeployedFixture();
	const [configuration] = fixture.state.resource.environments;
	if (configuration?.spec?.spec.case !== "service") throw new Error("the fixture configures a service");
	configuration.spec.spec.value.regions = {
		[WEST]: create(RegionTargetSchema, {
			enabled: false,
			cpu: "250m",
			memory: "256Mi",
			minReplicas: 2,
			maxReplicas: 2,
		}),
	};
	await renderResource(fixture, { group: "compute" });
	await toggle(EAST).click();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const east = fixture.api.requests(ResourceService, "updateResource")[0]?.regions?.targets[EAST];
	expect([east?.enabled, east?.cpu, east?.memory, east?.minReplicas, east?.maxReplicas]).toEqual([
		true,
		DEFAULTS.cpu,
		DEFAULTS.memory,
		DEFAULTS.minReplicas,
		DEFAULTS.maxReplicas,
	]);
});
