import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import type { Draft } from "@/lib/drafts";
import { EMPTY_SOURCE } from "@/lib/github-source";
import { draft as makeDraft, renderService, serviceFixture } from "../scaling/service-fixture";
import { githubBuild } from "./github-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy shop", exact: true });

function fixture() {
	const base = serviceFixture();
	base.api
		.on(GitHubService, {
			listInstallations: () => ({ installations: [{ id: 7n, accountLogin: "acme" }] }),
			listRepositories: () => ({
				repositories: [
					{ fullName: "acme/web", defaultBranch: "main", installationId: 7n },
					{ fullName: "acme/api", defaultBranch: "trunk", private: true, installationId: 7n },
				],
			}),
			listBranches: () => ({ branches: ["main", "dev"] }),
			getSource: () => ({ revision: 5n }),
			setSource: (request) => ({ source: { repository: request.repository, branch: request.branch }, revision: 6n }),
		})
		.on(BuildService, {
			createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
		});
	return base;
}

function repositoryDraft(edits: Draft["edits"] = {}): Draft {
	return { ...makeDraft(), image: "", edits: { source: EMPTY_SOURCE, isPublic: false, port: "8080", ...edits } };
}

async function pickRepository(name: string) {
	await page.getByRole("button", { name: "Repository", exact: true }).click();
	await page.getByRole("option", { name: new RegExp(name.replace("/", "\\/")) }).click();
}

test("Repository is a source next to Container image and needs a name before continuing", async () => {
	await renderService(fixture());
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await expect.element(field("Container image")).toBeVisible();
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await expect.element(field("Container image")).not.toBeInTheDocument();
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
	await field("Name").fill("shop");
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeEnabled();
	await ask.getByRole("button", { name: "Continue", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: "shop", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Repository", exact: true })).toBeVisible();
	await expect.element(field("Container image")).not.toBeInTheDocument();
});

test("a repository service is created, given its source, built and deployed in order", async () => {
	const { api } = await renderService(fixture(), repositoryDraft());
	await pickRepository("acme/web");
	await expect.element(page.getByRole("button", { name: "Branch", exact: true })).toHaveTextContent("main");
	await deploy().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(api.requests(GitHubService, "setSource")).toMatchObject([
		{ repository: "acme/web", branch: "main", folder: ".", revision: 5n, environmentId: "env-1" },
	]);
	expect(api.requests(BuildService, "createGitHubBuild")).toMatchObject([
		{ resourceId: "res-1", environmentId: "env-1" },
	]);
	const spec = api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec;
	expect(spec?.case === "service" && spec.value.build).toMatchObject({ type: "dockerfile", buildId: "build-1" });
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
});

test("deploying without a repository says what is missing and creates nothing", async () => {
	const { api } = await renderService(fixture(), repositoryDraft());
	await deploy().click();
	await expect.element(page.getByText("Choose a repository", { exact: true }).first()).toBeVisible();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("a deployment that fails after the build keeps the service and retries without building again", async () => {
	const service = fixture();
	let attempts = 0;
	service.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("no capacity", Code.ResourceExhausted);
			return { deploymentId: "dep-created" };
		},
	});
	const { api } = await renderService(service, repositoryDraft());
	await pickRepository("acme/web");
	await deploy().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent("The build started, but Loco couldn't create the deployment: No capacity.");
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(0);
	const retry = page.getByRole("button", { name: "Retry deployment", exact: true });
	await expect.element(retry).toBeEnabled();
	await retry.click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(api.requests(GitHubService, "setSource")).toHaveLength(1);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
});

const CHOSEN = { installationId: "7", repository: "acme/web", branch: "main", folder: ".", dockerfilePath: "" };

test("a draft that saved what an earlier attempt finished carries on after a reload", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = { resourceId: "res-1", sourceSaved: true, buildId: "build-1" };
	const { api } = await renderService(fixture(), draft);
	await expect
		.element(page.getByText("An earlier attempt created this service. Deploy again to finish it."))
		.toBeVisible();
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
	expect(api.requests(GitHubService, "setSource")).toHaveLength(0);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(0);
	const spec = api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec;
	expect(spec?.case === "service" && spec.value.build).toMatchObject({ type: "dockerfile", buildId: "build-1" });
});

test("a branch that cannot be saved can be changed before deploying again", async () => {
	const service = fixture();
	let attempts = 0;
	service.api.on(GitHubService, {
		setSource: (request) => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("branch main does not exist", Code.NotFound);
			return { source: { repository: request.repository, branch: request.branch }, revision: 6n };
		},
	});
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn't save the repository");
	const branch = page.getByRole("button", { name: "Branch", exact: true });
	await expect.element(branch).toBeEnabled();
	await branch.click();
	await page.getByRole("option", { name: "dev" }).click();
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(api.requests(GitHubService, "setSource")).toMatchObject([{ branch: "main" }, { branch: "dev" }]);
});
