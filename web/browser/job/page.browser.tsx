import { clone, create } from "@bufbuild/protobuf";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentSpecSchema,
	DeploymentStatus,
	PlacementStatus,
	RegionDeploymentTargetSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import {
	RegionAvailability,
	RegionTargetSchema,
	ResourceEnvironmentSchema,
	ResourceService,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { progressFixture, REGION, renderProgress } from "../deployments/progress-fixture";

/** The progress fixture's resource as a job built from a repository. */
function jobFixture(status = DeploymentStatus.BUILDING) {
	const fixture = progressFixture(status);
	const { api, resource, current } = fixture;
	const size = { cpu: "100m", memory: "128Mi" };
	resource.type = ResourceType.JOB;
	resource.environments = [
		create(ResourceEnvironmentSchema, {
			environmentId: "env-1",
			spec: { spec: { case: "job", value: { regions: { [REGION]: { ...size, enabled: true } } } } },
		}),
	];
	current.spec = create(DeploymentSpecSchema, {
		spec: { case: "job", value: { build: { type: "dockerfile", buildId: "build-1" }, regions: { [REGION]: size } } },
	});
	current.placements[0]!.replicas = [];
	current.placements[0]!.desiredReplicas = 1;
	api
		.on(ResourceService, { queryJobActivity: () => ({}), listJobRuns: () => ({}) })
		.on(GitHubService, { getSource: () => ({ revision: 1n }) });
	return fixture;
}

const panel = (name: string) => page.getByRole("region", { name, exact: true });
const runNow = () => page.getByRole("button", { name: "Run now", exact: true });

test("a job shows its build as it happens", async () => {
	const f = jobFixture();
	f.current.placements[0]!.status = PlacementStatus.PENDING;
	await renderProgress(f);
	const p = panel("Building");
	await expect.element(p.getByRole("button", { name: /^Build\s*,/ })).toHaveAttribute("aria-expanded", "true");
	await expect.element(p.getByRole("heading", { name: "Build log", exact: true })).toBeVisible();
});

test("a job whose build failed says why", async () => {
	const f = jobFixture(DeploymentStatus.FAILED);
	const problem = f.current.placements[0]!.problem!;
	problem.reason = "build_failed";
	problem.message = "The Dockerfile has no FROM line.";
	f.api.on(BuildService, {
		getBuild: () => ({ build: { id: "build-1", status: BuildStatus.FAILED } }),
	});
	await renderProgress(f);
	const alert = panel("Deploy failed").getByRole("alert");
	await expect.element(alert).toMatchTextContent("Build failed");
	await expect.element(alert).toMatchTextContent("The Dockerfile has no FROM line. Nothing was deployed.");
});

test("a job's deploy step counts no replicas", async () => {
	const f = jobFixture(DeploymentStatus.DEPLOYING);
	await renderProgress(f);
	const p = panel("Deploying");
	const deployStep = p.getByRole("button", { name: /^Deploy\s*,/ });
	await expect.element(deployStep).toBeDisabled();
	await expect.element(deployStep).not.toMatchTextContent("ready");
	await expect.element(p.getByRole("region", { name: "New version", exact: true })).not.toBeInTheDocument();
});

test("a job never deployed cannot be run, and says what to do first", async () => {
	const f = jobFixture();
	f.resource.environmentStatuses[0]!.regions = [];
	f.api.on(DeploymentService, { listDeployments: () => ({}) });
	await renderProgress(f);
	await expect.element(runNow()).toBeDisabled();
	await expect.element(runNow()).toHaveAttribute("title", "Deploy the job first.");
	await expect.element(page.getByText("Deploy the job first.", { exact: true }).first()).toBeVisible();
	await expect.element(page.getByText(/Use Run now|press Run now/)).not.toBeInTheDocument();
});

test("a job whose first version is building cannot be run yet", async () => {
	const f = jobFixture();
	const region = f.resource.environmentStatuses[0]!.regions[0]!;
	region.placementStatus = PlacementStatus.PENDING;
	region.placedDeploymentId = "";
	await renderProgress(f);
	await expect.element(runNow()).toBeDisabled();
	await expect.element(runNow()).toHaveAttribute("title", "Wait for the deploy to finish.");
});

test("a job can be run while a new version builds", async () => {
	const f = jobFixture();
	f.resource.environmentStatuses[0]!.regions[0]!.placementStatus = PlacementStatus.PENDING;
	f.api.on(ResourceService, { triggerJobRun: () => ({}) });
	await renderProgress(f);
	await runNow().click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent("Runs in us-ca-1");
});

test("canceling a job's deployment speaks of regions, not replicas", async () => {
	await renderProgress(jobFixture(DeploymentStatus.DEPLOYING));
	await panel("Deploying").getByRole("button", { name: "Cancel", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent("Regions that run it keep it.");
	await expect.element(dialog).not.toMatchTextContent("replicas");
});

test("a job with different sizes shows each region's size", async () => {
	const f = jobFixture();
	const spec = f.current.spec!.spec;
	if (spec.case !== "job") throw new Error("Expected job");
	spec.value.regions["us-va-1"] = create(RegionDeploymentTargetSchema, { cpu: "500m", memory: "512Mi" });
	await renderProgress(f);
	const p = panel("Building");
	await p.getByRole("button", { name: "Spec", exact: true }).click();
	await expect.element(p.getByText(`Size in ${REGION}`, { exact: true })).toBeVisible();
	await expect.element(p.getByText("Size in us-va-1", { exact: true })).toBeVisible();
	await expect.element(p.getByText("0.5 vCPU, 512 Mi", { exact: true })).toBeVisible();
});

/** An open job settings tab, and a deployment with more variables that someone else can make meanwhile. */
async function openSettings() {
	const f = jobFixture(DeploymentStatus.RUNNING);
	const { api, resource, current, previous } = f;
	const settings = resource.environments[0]!.spec?.spec;
	if (settings?.case !== "job") throw new Error("Expected job");
	settings.value.timeoutSeconds = 3600;
	const next = clone(DeploymentSchema, current);
	next.id = "deployment-next";
	if (next.spec?.spec.case !== "job" || current.spec?.spec.case !== "job") throw new Error("Expected job");
	current.spec.spec.value.env = { MODE: "fast" };
	next.spec.spec.value.env = { MODE: "fast", TEAM: "data" };
	let env = current.spec.spec.value.env;
	const nextRead = api.hold<{}>();
	api
		.on(ConfigService, {
			getConfig: () => ({ jobDefaults: { maxRetries: 5, maxTimeoutSeconds: 86400 }, sizeLimits: {} }),
		})
		.on(ResourceService, {
			listRegions: () => ({
				regions: [REGION, "us-va-1", "us-tx-1"].map((region) => ({
					region,
					availability: RegionAvailability.AVAILABLE,
				})),
			}),
			getResourceEnv: () => ({ env }),
			updateResource: () => ({}),
		})
		.on(DeploymentService, {
			getDeployment: async ({ deploymentId }) => {
				if (deploymentId !== next.id) return { deployment: deploymentId === current.id ? current : previous };
				await nextRead.response;
				return { deployment: next };
			},
			createDeployment: () => ({ deploymentId: "deployment-mine" }),
		});
	const { queryClient } = await renderProgress(f, "?env=production&tab=settings");
	return {
		api,
		resource,
		refetch: async () => {
			await queryClient.refetchQueries();
		},
		someoneDeploys: () => {
			resource.environmentStatuses[0]!.regions[0]!.deploymentId = next.id;
			env = { MODE: "fast", TEAM: "data" };
			void queryClient.refetchQueries();
		},
		answerNextDeployment: async () => {
			nextRead.release({});
			await expect.poll(() => queryClient.isFetching()).toBe(0);
		},
	};
}

const save = () => page.getByRole("button", { name: "Save", exact: true });

test("a deployment someone else makes during an edit keeps the edit and their variables", async () => {
	const f = await openSettings();
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	f.someoneDeploys();
	await expect
		.poll(() => f.api.requests(DeploymentService, "getDeployment").map((request) => request.deploymentId))
		.toContain("deployment-next");
	await expect.element(page.getByText("Loading resource")).not.toBeInTheDocument();
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("slow");
	await f.answerNextDeployment();
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("slow");
	await save().click();
	await expect.poll(() => f.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const spec = f.api.requests(DeploymentService, "createDeployment")[0]!.spec?.spec;
	expect(spec?.case === "job" ? spec.value.env : undefined).toEqual({ MODE: "slow", TEAM: "data" });
});

test("a region someone else adds during an edit stays, and the edit is asked for again", async () => {
	const f = await openSettings();
	const regions = page.getByRole("region", { name: "Regions", exact: true });
	await regions.getByRole("button", { name: /us-tx-1/ }).click();
	await page.getByRole("textbox", { name: "Description", exact: true }).fill("Nightly report");
	const environment = f.resource.environments[0]!;
	if (environment.spec?.spec.case !== "job") throw new Error("Expected job");
	environment.spec.spec.value.regions["us-va-1"] = create(RegionTargetSchema, {
		enabled: true,
		cpu: "100m",
		memory: "128Mi",
	});
	environment.revision = 2n;
	await f.refetch();
	await save().click();
	await expect.element(page.getByText("progress-ui changed since you opened it", { exact: true })).toBeVisible();
	await expect.element(regions.getByRole("button", { name: /us-va-1/ })).toHaveAttribute("aria-pressed", "true");
	await expect.element(regions.getByRole("button", { name: /us-tx-1/ })).toHaveAttribute("aria-pressed", "false");
	await expect.element(page.getByRole("textbox", { name: "Description", exact: true })).toHaveValue("Nightly report");
	expect(f.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});
