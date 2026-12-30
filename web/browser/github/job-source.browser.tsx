import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import {
	ResourceEnvironmentSchema,
	ResourceSchema,
	ResourceService,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { afterEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { toast } from "sonner";

import type { JobDraft, JobEdits } from "@/lib/drafts";
import { EMPTY_SOURCE } from "@/lib/github-source";
import { base, config, EAST, key, REGION, renderService, serviceFixture, WORKSPACE } from "../scaling/service-fixture";
import { githubBuild } from "./github-fixture";

// A toast outlives its test and covers the footer of the next draft panel.
afterEach(() => {
	toast.dismiss();
});

const jobDefaults = {
	cpu: "100m",
	memory: "128Mi",
	timeoutSeconds: 300,
	retries: 0,
	maxTimeoutSeconds: 3600,
	maxRetries: 5,
};
const SOURCE = { ...EMPTY_SOURCE, installationId: "7", repository: "acme/web", branch: "main" };

function jobFixture() {
	const fixture = serviceFixture();
	const job = create(ResourceSchema, {
		id: "job-new",
		workspaceId: WORKSPACE,
		name: "web",
		slug: "web",
		type: ResourceType.JOB,
	});
	let created = false;
	fixture.api
		.on(ConfigService, { getConfig: () => ({ ...config, jobDefaults }) })
		.on(ResourceService, {
			createResource: (request) => {
				created = true;
				job.environments = [
					create(ResourceEnvironmentSchema, {
						environmentId: request.environmentId,
						revision: 1n,
						spec: request.spec,
					}),
				];
				return { resourceId: job.id };
			},
			updateResource: () => ({}),
			getResource: (request) => {
				if (request.key.case === "resourceId" && created) return { resource: job };
				throw new ConnectError("resource not found", Code.NotFound);
			},
		})
		.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-job" }) })
		.on(GitHubService, {
			listInstallations: () => ({ installations: [{ id: 7n, accountLogin: "acme" }], configured: true }),
			listRepositories: () => ({ repositories: [{ fullName: "acme/web", defaultBranch: "main", installationId: 7n }] }),
			listBranches: () => ({ branches: ["main", "dev"] }),
			getSource: () => ({ revision: 1n }),
			setSource: () => ({ revision: 2n }),
		})
		.on(BuildService, {
			createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
			getBuild: () => ({ build: githubBuild() }),
		});
	return fixture;
}

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const ask = () => page.getByRole("dialog", { name: "New job", exact: true });
const sourceButton = (name: string) =>
	ask().getByRole("group", { name: "Source", exact: true }).getByRole("button", { name, exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy web", exact: true });
const saved = () => JSON.parse(localStorage.getItem(key) ?? "[]") as JobDraft[];

async function openDialog(fixture = jobFixture()) {
	return await renderService(fixture, undefined, `${base}/resources?env=production&new=job`);
}

async function openDraft(edits: JobEdits = {}, fixture = jobFixture()) {
	const draft: JobDraft = {
		type: "job",
		id: "draft-1",
		image: "",
		name: "web",
		slug: "web",
		createdMs: 0,
		edits: { source: SOURCE, ...edits },
	};
	localStorage.setItem(key, JSON.stringify([draft]));
	const view = await renderService(fixture, undefined, `${base}/resources?env=production&draft=draft-1`);
	await expect.element(deploy()).toBeEnabled();
	return view;
}

test("New job builds from a repository, names itself after it and opens a draft with it", async () => {
	await openDialog();
	await sourceButton("Repository").click();
	await expect.element(field("Container image")).not.toBeInTheDocument();
	await expect.element(ask().getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
	await ask().getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("option", { name: /acme\/web/ }).click();
	await expect.element(field("Name")).toHaveValue("web");
	await ask().getByRole("button", { name: "Continue", exact: true }).click();
	await expect.element(page.getByRole("button", { name: /^Repository\s*acme\/web on main/ })).toBeVisible();
	await expect.element(field("Container image")).not.toBeInTheDocument();
	expect(saved()[0]).toMatchObject({ type: "job", image: "", edits: { source: { repository: "acme/web" } } });
});

test("switching the job dialog between image and repository keeps what was typed", async () => {
	const { router } = await openDialog();
	await field("Container image").fill("nginx:1.27");
	await sourceButton("Repository").click();
	await ask().getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("option", { name: /acme\/web/ }).click();
	await sourceButton("Container image").click();
	await expect.element(field("Container image")).toHaveValue("nginx:1.27");
	await sourceButton("Repository").click();
	await expect
		.element(ask().getByRole("button", { name: "Repository", exact: true }).nth(1))
		.toHaveTextContent("acme/web");
	// The address holds the choice, so returning from GitHub lands on it. The address follows the page after a short delay.
	await expect.poll(() => router.state.location.search).toContain("new=job&from=repository");
});

test("a job from a repository is created, given its source, built and deployed in order", async () => {
	const { api, router } = await openDraft({ schedule: "0 3 * * *" });
	await deploy().click();
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/job-new`);
	expect(api.requests(ResourceService, "createResource")).toMatchObject([
		{ type: ResourceType.JOB, spec: { spec: { case: "job", value: { schedule: "0 3 * * *" } } } },
	]);
	expect(api.requests(GitHubService, "setSource")).toMatchObject([
		{ resourceId: "job-new", repository: "acme/web", branch: "main", folder: ".", revision: 1n },
	]);
	expect(api.requests(BuildService, "createGitHubBuild")).toMatchObject([{ resourceId: "job-new" }]);
	expect(api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{
			resourceId: "job-new",
			regions: [REGION],
			spec: { spec: { case: "job", value: { build: { type: "dockerfile", buildId: "build-1" } } } },
		},
	]);
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
	expect(saved()).toEqual([]);
});

test("a repository job whose deployment fails retries in other regions without building again", async () => {
	const fixture = jobFixture();
	let attempts = 0;
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("no capacity", Code.ResourceExhausted);
			return { deploymentId: "dep-job" };
		},
	});
	const { api, router } = await openDraft({}, fixture);
	await deploy().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent("The build started, but Loco couldn't create the deployment: No capacity.");
	await page.getByRole("button", { name: `${EAST} degraded`, exact: true }).click();
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/job-new`);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")).toMatchObject([
		{ job: { regions: { [REGION]: { enabled: true }, [EAST]: { enabled: true } } } },
	]);
});

test("a job Railpack may build takes one start command, and one with a Dockerfile path does not", async () => {
	const first = await openDraft();
	await page.getByRole("button", { name: /^Start command/ }).click();
	await expect.element(field("Start command")).toBeVisible();
	await first.unmount();
	await openDraft({ source: { ...SOURCE, dockerfilePath: "Dockerfile" } });
	await page.getByRole("button", { name: /^Start command/ }).click();
	await expect.element(page.getByRole("group", { name: "Command", exact: true })).toBeVisible();
	await expect.element(field("Start command")).not.toBeInTheDocument();
});

test("a job draft without a repository says what is missing and creates nothing", async () => {
	const { api } = await openDraft({ source: EMPTY_SOURCE });
	await deploy().click();
	await expect.element(page.getByText("Choose a repository", { exact: true }).first()).toBeVisible();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("a repository job's deployment refused for a variable can be corrected and retried", async () => {
	const fixture = jobFixture();
	let attempts = 0;
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("unknown secret: TOKEN", Code.FailedPrecondition);
			return { deploymentId: "dep-job" };
		},
	});
	const vars = [{ id: "v1", key: "API_TOKEN", value: "${{ secrets.TOKEN }}" }];
	const { api } = await openDraft({ vars }, fixture);
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Unknown secret");
	await page.getByRole("button", { name: /^Variables/ }).click();
	await field("Value of API_TOKEN").fill("plain");
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	const spec = api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec;
	expect(spec?.case === "job" && spec.value.env).toEqual({ API_TOKEN: "plain" });
});

test("a repository job's Variables and Start command stay locked after a lost reply", async () => {
	const fixture = jobFixture();
	fixture.api.loseReplies(DeploymentService, "createDeployment");
	await openDraft({}, fixture);
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("may have been deployed");
	for (const name of [/^Variables/, /^Start command/]) {
		expect(page.getByRole("button", { name }).element().closest("[inert]")).not.toBeNull();
	}
});
