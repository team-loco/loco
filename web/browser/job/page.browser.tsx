import { clone, create } from "@bufbuild/protobuf";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentSpecSchema,
	DeploymentStatus,
	PlacementStatus,
	RegionDeploymentTargetSchema,
	type JobDeploymentSpec,
} from "@gen/loco/deployment/v1/deployment_pb";
import { Code, ConnectError } from "@connectrpc/connect";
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
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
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

test("a failed run says why on its status, in its panel and on its attempt", async () => {
	const f = jobFixture(DeploymentStatus.RUNNING);
	const message = "The run failed.\nNo retries are left.";
	const run = { id: "run-1", outcome: JobRunOutcome.FAILED, message };
	const attempt = { podName: "run-1-a", exitCode: 137, reason: "Evicted", finishedAt: { seconds: 1n } };
	const retried = { podName: "run-1-b", exitCode: 0, finishedAt: { seconds: 2n } };
	f.api.on(ResourceService, {
		listJobRuns: () => ({ runs: [run] }),
		getJobRun: () => ({ run: { ...run, attempts: [attempt, retried] } }),
	});
	await renderProgress(f);
	const badge = page.getByRole("table").getByText("Failed", { exact: true });
	await badge.hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(message);
	await badge.click();
	const dialog = page.getByRole("dialog");
	const note = dialog.getByText(/No retries are left/);
	await expect.element(note).toBeVisible();
	expect((note.element() as HTMLElement).innerText).toBe(message);
	const table = dialog.getByRole("table", { name: "Attempts" });
	const row = table.getByRole("row").filter({ hasText: "Removed from its node" });
	await expect.element(row).toMatchTextContent(/137/);
	const reason = row.getByText("Removed from its node").element();
	expect(reason.scrollWidth).toBeLessThanOrEqual(reason.clientWidth);
	const scroller = table.element().parentElement!;
	await expect.poll(() => scroller.scrollWidth).toBeLessThanOrEqual(scroller.clientWidth);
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

/**
 * An open job settings tab, and a deployment with more variables whose read waits for a cue. Someone else makes
 * it, or with `savedDeploys` the page's own save does.
 */
async function openSettings({
	savedDeploys = false,
	variables = { MODE: "fast" },
}: { savedDeploys?: boolean; variables?: Record<string, string> } = {}) {
	const f = jobFixture(DeploymentStatus.RUNNING);
	const { api, resource, current, previous } = f;
	const settings = resource.environments[0]!.spec?.spec;
	if (settings?.case !== "job") throw new Error("Expected job");
	settings.value.timeoutSeconds = 3600;
	const next = clone(DeploymentSchema, current);
	next.id = "deployment-next";
	if (next.spec?.spec.case !== "job" || current.spec?.spec.case !== "job") throw new Error("Expected job");
	current.spec.spec.value.env = variables;
	next.spec.spec.value.env = { MODE: "fast", TEAM: "data" };
	next.spec.spec.value.command = ["./next"];
	let env = current.spec.spec.value.env;
	const nextRead = api.hold<{}>();
	const made = new Map<string, string>();
	/** What the server does to answer a save's requests. */
	const server: { update: () => void; deploy: (sent: JobDeploymentSpec) => void } = {
		update: () => {},
		deploy: () => {},
	};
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
			updateResource: (request) => {
				if (request.job !== undefined && request.revision !== resource.environments[0]!.revision)
					throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
				server.update();
				return {};
			},
		})
		.on(DeploymentService, {
			getDeployment: async ({ deploymentId }) => {
				if (deploymentId === previous.id) return { deployment: previous };
				if (deploymentId !== next.id) return { deployment: { ...current, id: deploymentId } };
				await nextRead.response;
				return { deployment: next };
			},
			createDeployment: ({ baseDeploymentId, idempotencyKey, spec }) => {
				const recorded = made.get(idempotencyKey);
				if (recorded !== undefined) return { deploymentId: recorded };
				const live = resource.environmentStatuses[0]!.regions[0]!.deploymentId;
				if (baseDeploymentId !== "" && baseDeploymentId !== live)
					throw new ConnectError("the base deployment is not live in every requested region", Code.FailedPrecondition);
				made.set(idempotencyKey, next.id);
				if (spec?.spec.case === "job") server.deploy(spec.spec.value);
				if (!savedDeploys) return { deploymentId: "deployment-mine" };
				resource.environmentStatuses[0]!.regions[0]!.deploymentId = next.id;
				return { deploymentId: next.id };
			},
		});
	const { queryClient } = await renderProgress(f, "?env=production&tab=settings");
	return {
		api,
		server,
		/** Runs what a save sent, as the API does before it answers. */
		run: (sent: JobDeploymentSpec) => {
			if (next.spec?.spec.case !== "job") throw new Error("Expected job");
			Object.assign(next.spec.spec.value, { env: sent.env, command: sent.command });
			env = sent.env;
			resource.environmentStatuses[0]!.regions[0]!.deploymentId = next.id;
			resource.environments[0]!.runRevision += 1n;
		},
		resource,
		refetch: async () => {
			await queryClient.refetchQueries();
		},
		someoneDeploys: () => {
			resource.environmentStatuses[0]!.regions[0]!.deploymentId = next.id;
			resource.environments[0]!.runRevision += 1n;
			env = { MODE: "fast", TEAM: "data" };
		},
		someoneAddsRegion: () => {
			settings.value.regions["us-va-1"] = create(RegionTargetSchema, { enabled: true, cpu: "100m", memory: "128Mi" });
			resource.environments[0]!.revision += 1n;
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
	void f.refetch();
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
	f.someoneAddsRegion();
	await f.refetch();
	await save().click();
	await expect.element(page.getByText("progress-ui changed since you opened it", { exact: true })).toBeVisible();
	await expect.element(regions.getByRole("button", { name: /us-va-1/ })).toHaveAttribute("aria-pressed", "true");
	await expect.element(regions.getByRole("button", { name: /us-tx-1/ })).toHaveAttribute("aria-pressed", "false");
	await expect.element(page.getByRole("textbox", { name: "Description", exact: true })).toHaveValue("Nightly report");
	expect(f.api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("an edit taken back follows what someone else saves", async () => {
	const f = await openSettings();
	const description = page.getByRole("textbox", { name: "Description", exact: true });
	await description.fill("Nightly report");
	await description.fill("");
	f.resource.description = "Weekly report";
	await f.refetch();
	await expect.element(description).toHaveValue("Weekly report");
	await expect.element(save()).not.toBeInTheDocument();
});

test("a saved job shows what it deployed without going back to the old values", async () => {
	const f = await openSettings({ savedDeploys: true });
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	await save().click();
	await expect
		.poll(() => f.api.requests(DeploymentService, "getDeployment").map((request) => request.deploymentId))
		.toContain("deployment-next");
	await expect.element(page.getByText("Saved", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("slow");
	await f.answerNextDeployment();
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Value of TEAM", exact: true })).toHaveValue("data");
});

test("a region someone else adds as the edit is saved stays, and the edit is asked for again", async () => {
	const f = await openSettings();
	const regions = page.getByRole("region", { name: "Regions", exact: true });
	await regions.getByRole("button", { name: /us-tx-1/ }).click();
	f.someoneAddsRegion();
	await save().click();
	await expect.element(page.getByText(/resource changed since it was loaded/i).first()).toBeVisible();
	await save().click();
	await expect.element(page.getByText("progress-ui changed since you opened it", { exact: true })).toBeVisible();
	await regions.getByRole("button", { name: /us-tx-1/ }).click();
	await save().click();
	await expect.poll(() => f.api.requests(ResourceService, "updateResource")).toHaveLength(2);
	const { job } = f.api.requests(ResourceService, "updateResource")[1]!;
	expect(Object.keys(job?.regions ?? {}).toSorted()).toEqual([REGION, "us-tx-1", "us-va-1"]);
});

test("a command someone else deploys as the edit is saved stays", async () => {
	const f = await openSettings();
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	f.someoneDeploys();
	await f.answerNextDeployment();
	await save().click();
	await expect.element(page.getByText(/changed while you were saving/).first()).toBeVisible();
	await save().click();
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	const [refused, saved] = f.api.requests(DeploymentService, "createDeployment");
	expect(refused).toMatchObject({ baseDeploymentId: "deployment-current", saveMask: { paths: ["env"] } });
	expect(saved).toMatchObject({ baseDeploymentId: "deployment-next", saveMask: { paths: ["env"] } });
	const spec = saved!.spec?.spec;
	expect(spec?.case === "job" ? [spec.value.command, spec.value.env] : undefined).toEqual([
		["./next"],
		{ MODE: "slow", TEAM: "data" },
	]);
});

test("a job rollback confirmed again after a lost reply resends its request", async () => {
	const f = jobFixture(DeploymentStatus.FAILED);
	f.previous.spec = clone(DeploymentSchema, f.current).spec!;
	f.api
		.on(DeploymentService, { createDeployment: () => ({ deploymentId: "deployment-mine" }) })
		.loseReplies(DeploymentService, "createDeployment");
	await renderProgress(f);
	await page.getByRole("button", { name: "Roll back", exact: true }).first().click();
	const dialog = page.getByRole("dialog");
	const confirm = dialog.getByRole("button", { name: "Roll back", exact: true });
	await confirm.click();
	await expect.poll(() => f.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await confirm.click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [first, second] = f.api.requests(DeploymentService, "createDeployment");
	expect(first?.idempotencyKey).not.toBe("");
	expect(second).toEqual(first);
});

test("a description and a variable save neither when someone else deployed first", async () => {
	const f = await openSettings();
	await f.answerNextDeployment();
	await page.getByRole("textbox", { name: "Description", exact: true }).fill("Nightly report");
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	f.someoneDeploys();
	await save().click();
	await expect.element(page.getByText(/changed while you were saving/).first()).toBeVisible();
	expect(f.api.requests(ResourceService, "updateResource")).toHaveLength(0);
	expect(f.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a job save whose reply was lost is sent again as the same request", async () => {
	const f = await openSettings();
	await f.answerNextDeployment();
	f.server.deploy = f.run;
	f.api.loseReplies(DeploymentService, "createDeployment");
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	await save().click();
	await expect.element(page.getByRole("alert").first()).toBeVisible();
	await save().click();
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("slow");
	const [first, second] = f.api.requests(DeploymentService, "createDeployment");
	expect(first?.idempotencyKey).not.toBe("");
	expect(second).toEqual(first);
});

test("retries and a variable saved together edit the version the retries rolled out, also after a lost reply", async () => {
	const f = await openSettings();
	await f.answerNextDeployment();
	f.server.update = () => {
		f.resource.environmentStatuses[0]!.regions[0]!.deploymentId = "deployment-retries";
		f.resource.environments[0]!.revision += 1n;
	};
	f.server.deploy = f.run;
	f.api.loseReplies(DeploymentService, "createDeployment");
	await page.getByRole("textbox", { name: "Retries", exact: true }).fill("2");
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	await save().click();
	await expect.element(page.getByText(/The settings saved, but the new version did not deploy/).first()).toBeVisible();
	await save().click();
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	expect(f.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const [first, second] = f.api.requests(DeploymentService, "createDeployment");
	expect(first).toMatchObject({ baseDeploymentId: "deployment-retries", saveMask: { paths: ["env"] } });
	expect(second).toEqual(first);
});

test("a variable the page reads back after a lost reply is saved", async () => {
	const f = await openSettings();
	await f.answerNextDeployment();
	f.server.deploy = f.run;
	f.api.loseReplies(DeploymentService, "createDeployment");
	await page.getByRole("textbox", { name: "Value of MODE", exact: true }).fill("slow");
	await save().click();
	await expect.element(page.getByRole("alert").first()).toBeVisible();
	await f.refetch();
	await expect.element(save()).not.toBeInTheDocument();
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("slow");
});

test("a job save repeats the same request when its variables come back in another order", async () => {
	const f = await openSettings({ variables: { MODE: "fast", TEAM: "data" } });
	await f.answerNextDeployment();
	f.server.deploy = (sent) => {
		f.run({ ...sent, env: Object.fromEntries(Object.entries(sent.env).toReversed()) });
	};
	f.api.loseReplies(DeploymentService, "createDeployment");
	const variables = page.getByRole("region", { name: "Variables", exact: true });
	await variables.getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("textbox", { name: "Variable name", exact: true }).last().fill("BUCKET");
	await page.getByRole("textbox", { name: "Value of BUCKET", exact: true }).fill("reports");
	await save().click();
	await expect.element(page.getByRole("alert").first()).toBeVisible();
	await save().click();
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	const [first, second] = f.api.requests(DeploymentService, "createDeployment");
	const names = [first, second].map((sent) =>
		sent?.spec?.spec.case === "job" ? Object.keys(sent.spec.spec.value.env) : [],
	);
	expect(names).toEqual([
		["MODE", "TEAM", "BUCKET"],
		["BUCKET", "TEAM", "MODE"],
	]);
	expect(second?.idempotencyKey).toBe(first?.idempotencyKey);
});

test("a job managed by loco.yaml offers no schedule change", async () => {
	const f = jobFixture();
	f.resource.partial = "app";
	await renderProgress(f);
	await expect.element(panel("Schedule")).toBeVisible();
	await expect.element(panel("Schedule").getByText("Change", { exact: true })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Logs", exact: true })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: "Change schedule", exact: true })).not.toBeInTheDocument();
});
