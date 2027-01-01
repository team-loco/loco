import { clone, create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentKind, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import {
	JobSpecSchema,
	RegionAvailability,
	RegionTargetSchema,
	ResourceEnvironmentSchema,
	RunSettingsSchema,
	ResourceService,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { renderResource, settingsFixture, WEST } from "../settings/settings-fixture";

const PRODUCTION = { id: "env-1", workspaceId: "ws-1", slug: "production", name: "Production" };
const STAGING = { id: "env-2", workspaceId: "ws-1", slug: "staging", name: "Staging" };
const PREVIEW = { id: "env-3", workspaceId: "ws-1", slug: "qa", name: "Preview" };
const PULL_REQUEST = { id: "env-4", workspaceId: "ws-1", slug: "pr-7", name: "pr-7", kind: EnvironmentKind.PREVIEW };
const OVERVIEW = "/org/org-1/wks/ws-1/resource/res-1?env=production";

/** A service with settings only in the given environments, none in production, and no deployment. */
function notInProduction(sources: string[]) {
	const fixture = settingsFixture();
	const [stored] = fixture.state.resource.environments;
	if (stored === undefined) throw new Error("the fixture configures a service");
	fixture.state.resource.environments = sources.map((environmentId) =>
		clone(ResourceEnvironmentSchema, { ...stored, environmentId }),
	);
	fixture.state.resource.domains = [];
	fixture.state.deployments = [];
	fixture.api.on(EnvironmentService, {
		addResource: ({ environmentId, sourceEnvironmentId }) => {
			const source = fixture.state.resource.environments.find((c) => c.environmentId === sourceEnvironmentId);
			if (source === undefined) throw new Error("the copy names an environment without settings");
			fixture.state.resource.environments.push(clone(ResourceEnvironmentSchema, { ...source, environmentId }));
			return {};
		},
	});
	return fixture;
}

const notIn = () => page.getByText("Not in Production yet", { exact: true });
const add = () => page.getByRole("button", { name: "Add to Production", exact: true });

test("a service not in the environment adds itself from the one environment that has it, deploying nothing", async () => {
	const fixture = notInProduction([STAGING.id]);
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await expect.element(notIn()).toBeVisible();
	await expect.element(page.getByText("copied from Staging", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Resource settings", exact: true })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Scale", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByText("Copy settings from", { exact: true })).not.toBeInTheDocument();
	await add().click();
	await expect.poll(() => fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(1);
	const [request] = fixture.api.requests(EnvironmentService, "addResource");
	expect([request?.resourceId, request?.environmentId, request?.sourceEnvironmentId]).toEqual([
		"res-1",
		PRODUCTION.id,
		STAGING.id,
	]);
	await expect.element(notIn()).not.toBeInTheDocument();
	await expect.element(page.getByText("Not deployed yet", { exact: true })).toBeVisible();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

const ownVolume = "gets its own empty volume of the same size, or the one it still has";

test("a service with a volume in the source says what volume the environment gets", async () => {
	const fixture = notInProduction([STAGING.id]);
	fixture.state.resource.environments[0]!.run = create(RunSettingsSchema, {
		volume: { volumeId: "res-vol", path: "/data" },
	});
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	const sentence = page.getByText(ownVolume, { exact: false });
	await expect.element(sentence).toMatchTextContent(`Production ${ownVolume}`);
	await expect.element(sentence.getByText("Production", { exact: true })).toBeVisible();
});

test("a service without a volume says nothing about one", async () => {
	await renderResource(notInProduction([STAGING.id]), { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await expect.element(page.getByText("copied from Staging", { exact: false })).toBeVisible();
	await expect.element(page.getByText(ownVolume, { exact: false })).not.toBeInTheDocument();
});

test("with several environments to copy from, the picked one is the source", async () => {
	const fixture = notInProduction([STAGING.id, PREVIEW.id]);
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING, PREVIEW] });
	await expect.element(notIn()).toBeVisible();
	await page.getByRole("button", { name: "Copy settings from", exact: true }).click();
	await page.getByRole("option", { name: "Preview", exact: true }).click();
	await add().click();
	await expect.poll(() => fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(1);
	expect(fixture.api.requests(EnvironmentService, "addResource")[0]?.sourceEnvironmentId).toBe(PREVIEW.id);
});

test("settings of a service not in the environment offer to add it, then open on its copied regions", async () => {
	const fixture = notInProduction([STAGING.id]);
	const spec = fixture.state.resource.environments[0]?.spec?.spec;
	if (spec?.case !== "service") throw new Error("the fixture configures a service");
	spec.value.regions = { [WEST]: create(RegionTargetSchema, { enabled: true, cpu: "100m", memory: "128Mi" }) };
	fixture.api.on(ResourceService, {
		listRegions: () => ({ regions: [{ region: WEST, availability: RegionAvailability.AVAILABLE }] }),
	});
	await renderResource(fixture, { group: "compute", environments: [PRODUCTION, STAGING] });
	await expect.element(notIn()).toBeVisible();
	await expect.element(page.getByText("has no settings in this environment", { exact: false })).not.toBeInTheDocument();
	await add().click();
	await expect
		.element(page.getByRole("button", { name: `Run in ${WEST}`, exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	expect(fixture.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("a job not in the environment adds itself the same way", async () => {
	const fixture = notInProduction([STAGING.id]);
	fixture.state.resource.type = ResourceType.JOB;
	for (const config of fixture.state.resource.environments)
		config.spec = {
			$typeName: "loco.resource.v1.ResourceSpec",
			spec: {
				case: "job",
				value: create(JobSpecSchema, { schedule: "0 9 * * *", regions: { [WEST]: { enabled: true } } }),
			},
		};
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await expect.element(notIn()).toBeVisible();
	const runNow = page.getByRole("button", { name: "Run now", exact: true });
	await expect.element(runNow).toBeDisabled();
	await add().click();
	await expect.poll(() => fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(1);
	await expect.element(notIn()).not.toBeInTheDocument();
	await expect.element(page.getByText("Deploy the job first.", { exact: true }).first()).toBeVisible();
	await expect.element(runNow).toBeDisabled();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a reader of the workspace sees the state with Add disabled, and sends nothing", async () => {
	const fixture = notInProduction([STAGING.id]);
	await renderResource(fixture, {
		route: OVERVIEW,
		environments: [PRODUCTION, STAGING],
		scopes: [{ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope: Scope.READ }],
	});
	await expect.element(notIn()).toBeVisible();
	await expect.element(add()).toBeDisabled();
	await expect.element(add()).toHaveAttribute("title", "Requires Write on the workspace");
	expect(fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(0);
});

test("a refused add says why and can be tried again", async () => {
	const fixture = notInProduction([STAGING.id]);
	fixture.api.on(EnvironmentService, {
		addResource: () => {
			throw new ConnectError("the resource already has settings in this environment", Code.AlreadyExists);
		},
	});
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await add().click();
	await expect
		.element(page.getByText("the resource already has settings in this environment", { exact: false }).first())
		.toBeVisible();
	await expect.element(notIn()).toBeVisible();
	await expect.element(add()).toBeEnabled();
	await add().click();
	await expect.poll(() => fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(2);
});

test("a service with settings in no environment says to deploy it, with nothing to add", async () => {
	const fixture = notInProduction([]);
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await expect.element(notIn()).toBeVisible();
	await expect.element(page.getByText("has settings in no environment", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Add to/ })).not.toBeInTheDocument();
});

test("a job's settings tab shows the state where the job is not in the environment", async () => {
	const fixture = notInProduction([STAGING.id]);
	fixture.state.resource.type = ResourceType.JOB;
	for (const config of fixture.state.resource.environments)
		config.spec = {
			$typeName: "loco.resource.v1.ResourceSpec",
			spec: { case: "job", value: create(JobSpecSchema, { regions: { [WEST]: { enabled: true } } }) },
		};
	await renderResource(fixture, { group: "compute", environments: [PRODUCTION, STAGING] });
	await expect.element(notIn()).toBeVisible();
	await expect.element(page.getByText("Settings for Public Shop in Production", { exact: true })).toBeVisible();
	await add().click();
	await expect.element(notIn()).not.toBeInTheDocument();
	await expect.element(page.getByRole("region", { name: "Regions", exact: false }).first()).toBeVisible();
});

test("a preview environment is never a source of the copy", async () => {
	const fixture = notInProduction([STAGING.id, PULL_REQUEST.id]);
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING, PULL_REQUEST] });
	await expect.element(page.getByText("copied from Staging", { exact: false })).toBeVisible();
	await expect.element(page.getByText("Copy settings from", { exact: true })).not.toBeInTheDocument();
	await add().click();
	await expect.poll(() => fixture.api.requests(EnvironmentService, "addResource")).toHaveLength(1);
	expect(fixture.api.requests(EnvironmentService, "addResource")[0]?.sourceEnvironmentId).toBe(STAGING.id);
});

test("a preview environment's page offers no add", async () => {
	const fixture = notInProduction([STAGING.id]);
	await renderResource(fixture, {
		route: "/org/org-1/wks/ws-1/resource/res-1?env=pr-7",
		environments: [PRODUCTION, STAGING, PULL_REQUEST],
	});
	await expect.element(page.getByText("Not in pr-7 yet", { exact: true })).toBeVisible();
	await expect
		.element(page.getByText("A preview takes its settings from its base environment", { exact: false }))
		.toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Add to/ })).not.toBeInTheDocument();
});

test("after Add, the overview deploys the copied settings without a spec", async () => {
	const fixture = notInProduction([STAGING.id]);
	const [stored] = fixture.state.resource.environments;
	if (stored === undefined) throw new Error("the fixture configures staging");
	stored.run = create(RunSettingsSchema, {
		build: { type: "image", image: "registry.example.com/echo:1" },
		env: { LOG_LEVEL: "info" },
	});
	await renderResource(fixture, { route: OVERVIEW, environments: [PRODUCTION, STAGING] });
	await add().click();
	await expect.element(page.getByText("Deploy it here, or run", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: "Deploy", exact: true }).click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [request] = fixture.api.requests(DeploymentService, "createDeployment");
	expect([request?.resourceId, request?.environmentId, request?.spec]).toEqual(["res-1", PRODUCTION.id, undefined]);
});
