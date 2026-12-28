import { create } from "@bufbuild/protobuf";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import {
	DeploymentService,
	DeploymentSpecSchema,
	DeploymentStatus,
	PlacementStatus,
	RegionDeploymentTargetSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import {
	ResourceEnvironmentSchema,
	ResourceService,
	ResourceStatus,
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

/** A job no region has a deployment of. */
function undeployed() {
	const fixture = jobFixture();
	const status = fixture.resource.environmentStatuses[0]!;
	status.regions = [];
	fixture.api.on(DeploymentService, { listDeployments: () => ({}) });
	return fixture;
}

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
	await renderProgress(undeployed());
	await expect.element(runNow()).toBeDisabled();
	await expect.element(runNow()).toHaveAttribute("title", "Deploy the job first.");
	await expect.element(page.getByText("Deploy the job first.", { exact: true }).first()).toBeVisible();
	await expect.element(page.getByText(/Use Run now|press Run now/)).not.toBeInTheDocument();
});

test("a job whose deploy has not reached a region cannot be run yet", async () => {
	const f = jobFixture();
	f.resource.environmentStatuses[0]!.regions[0]!.placementStatus = PlacementStatus.PENDING;
	await renderProgress(f);
	await expect.element(runNow()).toBeDisabled();
	await expect.element(runNow()).toHaveAttribute("title", "Wait for the deploy to finish.");
});

test("a deployed job can be run", async () => {
	const f = jobFixture(DeploymentStatus.RUNNING);
	const region = f.resource.environmentStatuses[0]!.regions[0]!;
	region.placementStatus = PlacementStatus.RUNNING;
	region.status = ResourceStatus.HEALTHY;
	await renderProgress(f);
	await expect.element(runNow()).toBeEnabled();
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
