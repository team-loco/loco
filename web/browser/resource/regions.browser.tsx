import { DeploymentService, FailurePolicySchema, RestartPolicy } from "@gen/loco/deployment/v1/deployment_pb";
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

/** The fixture's API with both checks: a region save against the revision, a policy save against its base. */
function checkedFixture() {
	const fixture = neverDeployedFixture();
	const configuration = fixture.state.resource.environments[0]!;
	const spec = configuration.spec!.spec;
	if (spec.case !== "service") throw new Error("the fixture configures a service");
	const server = { down: false };
	fixture.api.on(ResourceService, {
		updateResource: ({ regions, revision, failurePolicy, baseFailurePolicy }) => {
			if (server.down) throw new ConnectError("down", Code.Unavailable);
			const regionsMoved = regions !== undefined && revision !== configuration.revision;
			const policyMoved =
				failurePolicy !== undefined && !equals(FailurePolicySchema, baseFailurePolicy!, configuration.failurePolicy!);
			if (regionsMoved || policyMoved) throw new ConnectError("moved", Code.FailedPrecondition);
			if (regions !== undefined) spec.value.regions = regions.targets;
			if (failurePolicy !== undefined) configuration.failurePolicy = failurePolicy;
			configuration.revision += 1n;
			return {};
		},
	});
	const theirs = {
		regions: () => {
			spec.value.regions[WEST]!.cpu = "500m";
			configuration.revision += 1n;
		},
		policy: () => {
			configuration.failurePolicy = create(FailurePolicySchema, {
				restartPolicy: RestartPolicy.ALWAYS,
				deployTimeoutSeconds: 300,
			});
			configuration.revision += 1n;
		},
	};
	return { fixture, server, configuration, regions: () => spec.value.regions, theirs };
}

const saveButton = () => page.getByRole("button", { name: "Save", exact: true });
const always = () => page.getByRole("button", { name: "Always", exact: true });

async function editRegionsAndTimeout(fixture: ReturnType<typeof regionsFixture>) {
	await renderResource(fixture, { group: "compute" });
	await toggle(EAST).click();
	await openGroup("Rollout");
	await field("Deploy timeout").fill("600");
}

test("regions and the failure policy save in one request, and a failed one keeps both edits", async () => {
	const { fixture, server, configuration, regions } = checkedFixture();
	server.down = true;
	await editRegionsAndTimeout(fixture);
	await saveButton().click();
	await expect.element(page.getByText("Some changes to Public Shop were not saved", { exact: true })).toBeVisible();
	await expect.element(page.getByText("2 unsaved changes", { exact: true })).toBeVisible();
	await openGroup("Rollout");
	await expect.element(field("Deploy timeout")).toHaveValue("600");
	server.down = false;
	await saveButton().click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(Object.keys(regions()).toSorted()).toEqual([WEST, EAST].toSorted());
	expect(configuration.failurePolicy?.deployTimeoutSeconds).toBe(600);
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(2);
});

test("a policy someone else changed keeps the region and policy edits for the next save", async () => {
	const { fixture, configuration, regions, theirs } = checkedFixture();
	await editRegionsAndTimeout(fixture);
	theirs.policy();
	await saveButton().click();
	await expect
		.element(page.getByText("Showing its current settings with your changes on top. Check them and save again."))
		.toBeVisible();
	await expect.element(always()).toHaveAttribute("aria-pressed", "true");
	await expect.element(field("Deploy timeout")).toHaveValue("600");
	await saveButton().click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(Object.keys(regions()).toSorted()).toEqual([WEST, EAST].toSorted());
	expect(configuration.failurePolicy).toMatchObject({ restartPolicy: RestartPolicy.ALWAYS, deployTimeoutSeconds: 600 });
});

for (const both of [false, true])
	test(`regions someone else changed${both ? " with the policy" : ""} drop the region edits, say so and keep the policy edit`, async () => {
		const { fixture, configuration, regions, theirs } = checkedFixture();
		await editRegionsAndTimeout(fixture);
		theirs.regions();
		if (both) theirs.policy();
		await saveButton().click();
		const notice = page.getByText("Make your region changes again.", { exact: false });
		await expect.element(notice).toBeVisible();
		const policyNote = page.getByText("Its restarts and timeout changed too. Check them before you save.", {
			exact: false,
		});
		if (both) await expect.element(policyNote).toBeVisible();
		else await expect.element(policyNote).not.toBeInTheDocument();
		await expect.element(field("Deploy timeout")).toHaveValue("600");
		await saveButton().click();
		await expect.element(discard()).not.toBeInTheDocument();
		expect(Object.keys(regions())).toEqual([WEST]);
		expect(regions()[WEST]?.cpu).toBe("500m");
		expect(configuration.failurePolicy).toMatchObject({
			restartPolicy: both ? RestartPolicy.ALWAYS : RestartPolicy.ON_FAILURE,
			deployTimeoutSeconds: 600,
		});
	});

test("a region edit alone is dropped when someone else changed the policy", async () => {
	const { fixture, regions, theirs } = checkedFixture();
	await renderResource(fixture, { group: "compute" });
	await toggle(EAST).click();
	theirs.policy();
	await saveButton().click();
	await expect.element(page.getByText("Make your region changes again.", { exact: false })).toBeVisible();
	await expect.element(toggle(EAST)).toHaveAttribute("aria-pressed", "false");
	expect(Object.keys(regions())).toEqual([WEST]);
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
