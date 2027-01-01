import { create, toJson } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, BuildStatus, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { CreateDeploymentRequestSchema, DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import type { DraftEdits, ServiceDraft } from "@/lib/drafts";
import { EMPTY_SOURCE, type SourceForm } from "@/lib/github-source";
import type { FakeApi, Held } from "../fixture";
import {
	draft as makeDraft,
	config,
	DOMAIN,
	EAST,
	key,
	REGION,
	renderService,
	serviceFixture,
} from "../scaling/service-fixture";
import { githubBuild } from "./github-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy shop", exact: true });

function fixture() {
	const base = serviceFixture();
	base.api
		.on(GitHubService, {
			listInstallations: () => ({ installations: [{ id: 7n, accountLogin: "acme" }], configured: true }),
			listRepositories: () => ({
				repositories: [
					{ fullName: "acme/web", defaultBranch: "main", installationId: 7n },
					{ fullName: "acme/api", defaultBranch: "trunk", private: true, installationId: 7n },
				],
			}),
			listBranches: () => ({ branches: ["main", "dev"] }),
			getExposedPort: () => ({}),
			getSource: () => ({ revision: 5n }),
			setSource: (request) => ({ source: { repository: request.repository, branch: request.branch }, revision: 6n }),
		})
		.on(BuildService, {
			createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
			getBuild: () => ({ build: githubBuild() }),
		});
	return base;
}

const summary = () => page.getByRole("button", { name: /^Repository\s*acme\/web/ });

function repositoryDraft(edits: DraftEdits = {}): ServiceDraft {
	return { ...makeDraft(), image: "", edits: { source: EMPTY_SOURCE, isPublic: false, port: "8080", ...edits } };
}

async function pickRepository(name: string) {
	await page.getByRole("button", { name: "Repository", exact: true }).click();
	await page.getByRole("option", { name: new RegExp(name.replace("/", "\\/")) }).click();
}

test("Repository picks the repository in the dialog, names the service after it and carries it to the draft", async () => {
	await renderService(fixture());
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await expect.element(field("Container image")).toBeVisible();
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await expect.element(field("Container image")).not.toBeInTheDocument();
	await expect.element(field("Name")).not.toBeInTheDocument();
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
	await ask.getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("option", { name: /acme\/web/ }).click();
	await expect.element(ask.getByRole("button", { name: "Branch", exact: true })).toHaveTextContent("main");
	await expect.element(field("Name")).toHaveValue("web");
	await ask.getByRole("button", { name: "Continue", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: "web", exact: true })).toBeVisible();
	await expect.element(summary()).toMatchTextContent("acme/web on main");
});

test("the dialog keeps the chosen repository and name when it is opened again at the same address", async () => {
	const first = await renderService(fixture());
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await ask.getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("option", { name: /acme\/api/ }).click();
	await field("Name").fill("storefront");
	const { pathname, search } = first.router.state.location;
	await first.router.navigate(pathname);
	await expect.element(ask).not.toBeInTheDocument();
	await first.router.navigate(pathname + search);
	await expect
		.element(ask.getByRole("button", { name: "Repository", exact: true }).nth(1))
		.toHaveTextContent("acme/api");
	await expect.element(ask.getByRole("button", { name: "Branch", exact: true })).toHaveTextContent("trunk");
	await expect.element(field("Name")).toHaveValue("storefront");
});

test("the dialog stays editable when the tab's session storage refuses writes", async () => {
	const full = {
		getItem: () => null,
		setItem: () => {
			throw new DOMException("full", "QuotaExceededError");
		},
		removeItem: () => undefined,
		clear: () => undefined,
	};
	vi.stubGlobal("sessionStorage", full);
	try {
		await renderService(fixture());
		await field("Container image").fill("nginx:1.27");
		await expect.element(field("Container image")).toHaveValue("nginx:1.27");
		await expect.element(field("Name")).toHaveValue("nginx");
	} finally {
		vi.unstubAllGlobals();
	}
});

test("a folder typed while a repository lookup runs survives the lookup", async () => {
	const service = fixture();
	const held = service.api.hold<{ repository: { fullName: string; defaultBranch: string; installationId: bigint } }>();
	service.api.on(GitHubService, { resolveRepository: async () => await held.response });
	await renderService(service);
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await ask.getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("combobox", { name: "Search repositories" }).fill("acme/elsewhere");
	await page.getByRole("option", { name: "Use acme/elsewhere" }).click();
	await expect.poll(() => service.api.requests(GitHubService, "resolveRepository")).toHaveLength(1);
	await field("Folder").fill("services/web");
	held.release({ repository: { fullName: "acme/elsewhere", defaultBranch: "trunk", installationId: 7n } });
	await expect
		.element(ask.getByRole("button", { name: "Repository", exact: true }).nth(1))
		.toHaveTextContent("acme/elsewhere");
	await expect.element(field("Folder")).toHaveValue("services/web");
});

test("a repository picked while another one is looked up stays picked", async () => {
	const service = fixture();
	const held = service.api.hold<{ repository: { fullName: string; defaultBranch: string; installationId: bigint } }>();
	const answered = vi.fn();
	service.api.on(GitHubService, {
		resolveRepository: async () => {
			const reply = await held.response;
			setTimeout(answered, 100);
			return reply;
		},
	});
	await renderService(service);
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	const repository = ask.getByRole("button", { name: "Repository", exact: true }).nth(1);
	await repository.click();
	await page.getByRole("combobox", { name: "Search repositories" }).fill("acme/elsewhere");
	await page.getByRole("option", { name: "Use acme/elsewhere" }).click();
	await expect.poll(() => service.api.requests(GitHubService, "resolveRepository")).toHaveLength(1);
	await repository.click();
	await page.getByRole("option", { name: /acme\/api/ }).click();
	await expect.element(repository).toHaveTextContent("acme/api");
	held.release({ repository: { fullName: "acme/elsewhere", defaultBranch: "trunk", installationId: 7n } });
	await expect.poll(() => answered.mock.calls.length).toBe(1);
	await expect.element(repository).toHaveTextContent("acme/api");
});

test("a bad folder in the dialog says why Continue is off", async () => {
	await renderService(fixture());
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await ask.getByRole("button", { name: "Repository", exact: true }).nth(1).click();
	await page.getByRole("option", { name: /acme\/web/ }).click();
	await field("Folder").fill("/x");
	await expect.element(ask.getByText("The folder must be relative to the repository")).toBeVisible();
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
});

test("the gear next to Account starts a GitHub connection to change access", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		startInstallation: () => {
			throw new ConnectError("github is down", Code.Internal);
		},
	});
	await renderService(service, repositoryDraft());
	await page.getByRole("button", { name: "Manage GitHub access", exact: true }).click();
	await expect.poll(() => service.api.requests(GitHubService, "startInstallation")).toHaveLength(1);
	await expect.element(page.getByText("Github is down.", { exact: false })).toBeVisible();
});

test("Retry after the repositories fail asks for them again and not for branches of no repository", async () => {
	const service = fixture();
	let fail = true;
	service.api.on(GitHubService, {
		listRepositories: () => {
			if (fail) throw new ConnectError("github is down", Code.Internal);
			return { repositories: [{ fullName: "acme/web", defaultBranch: "main", installationId: 7n }] };
		},
	});
	await renderService(service, repositoryDraft());
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load from GitHub" });
	await expect.element(banner).toBeVisible();
	fail = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(banner).not.toBeInTheDocument();
	expect(service.api.requests(GitHubService, "listBranches")).toHaveLength(0);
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

test("a repository deploy whose reply is lost keeps the service and asks to check it before retrying", async () => {
	const service = fixture();
	service.api.unreachable(DeploymentService, "createDeployment");
	await renderService(service, repositoryDraft());
	await pickRepository("acme/web");
	await deploy().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent("The service was created and may have been deployed. Check it before deploying again.");
});

const CHOSEN = { installationId: "7", repository: "acme/web", branch: "main", folder: ".", dockerfilePath: "" };

/** A repository service whose address reads as taken once its resource exists. */
function publicService() {
	const service = fixture();
	service.api.on(DomainService, {
		checkDomainAvailability: () => ({ isAvailable: service.state.resources.length === 0 }),
	});
	return service;
}

const retry = () => page.getByRole("button", { name: "Retry deployment", exact: true });

async function expectOwnAddressIsNotAnError() {
	await expect.element(page.getByText("is taken")).not.toBeInTheDocument();
	await expect.element(page.getByText("Already on this resource")).not.toBeInTheDocument();
}

test("while the first deployment is created the button keeps its name and the address is not reported as taken", async () => {
	const service = publicService();
	const held = service.api.hold<{ deploymentId: string }>();
	service.api.on(DeploymentService, { createDeployment: async () => await held.response });
	const { api } = await renderService(service, repositoryDraft({ isPublic: true, source: CHOSEN }));
	await deploy().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await expect.element(deploy()).toBeDisabled();
	await expect.element(retry()).not.toBeInTheDocument();
	await expectOwnAddressIsNotAnError();
	held.release({ deploymentId: "dep-created" });
});

test("after a failed deployment the address is shown as the service's own and not as an error", async () => {
	const service = publicService();
	service.api.on(DeploymentService, {
		createDeployment: () => {
			throw new ConnectError("no capacity", Code.ResourceExhausted);
		},
	});
	await renderService(service, repositoryDraft({ isPublic: true, source: CHOSEN }));
	await deploy().click();
	await expect.element(retry()).toBeEnabled();
	await expect.element(page.getByText("is on", { exact: false }).first()).toBeVisible();
	await expectOwnAddressIsNotAnError();
});

test("while a retry is in flight the button keeps reading Retry deployment", async () => {
	const service = publicService();
	const held = service.api.hold<{ deploymentId: string }>();
	let attempts = 0;
	service.api.on(DeploymentService, {
		createDeployment: async () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("no capacity", Code.ResourceExhausted);
			return await held.response;
		},
	});
	const { api } = await renderService(service, repositoryDraft({ isPublic: true, source: CHOSEN }));
	await deploy().click();
	await expect.element(retry()).toBeEnabled();
	await retry().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	await expect.element(retry()).toBeDisabled();
	await expect.element(deploy()).not.toBeInTheDocument();
	held.release({ deploymentId: "dep-created" });
});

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

test("the repository option is disabled with the reason when the server has no app", async () => {
	const service = fixture();
	service.api.on(GitHubService, { listInstallations: () => ({ installations: [], configured: false }) });
	await renderService(service);
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await expect.element(ask.getByRole("button", { name: "Repository", exact: true })).toBeDisabled();
	await expect.element(ask).toMatchTextContent("Deploying from a repository isn't set up on this Loco server.");
	await expect.element(field("Container image")).toBeVisible();
});

test("choosing Repository with no connected account offers to connect one before continuing", async () => {
	const service = fixture();
	service.api.on(GitHubService, { listInstallations: () => ({ installations: [], configured: true }) });
	await renderService(service);
	const ask = page.getByRole("dialog", { name: "New resource", exact: true });
	await ask.getByRole("button", { name: "Repository", exact: true }).click();
	await expect.element(ask).toMatchTextContent("Connect a GitHub account to build from its repositories.");
	await expect.element(ask.getByRole("button", { name: "Connect GitHub", exact: true })).toBeEnabled();
	await expect.element(field("Name")).not.toBeInTheDocument();
	await expect.element(ask.getByRole("button", { name: "Continue", exact: true })).toBeDisabled();
});

test("each step of a repository deploy is kept as soon as it is done", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		setSource: () => {
			throw new ConnectError("branch main does not exist", Code.NotFound);
		},
	});
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn't save the repository");
	const stored = JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[];
	expect(stored[0]?.progress).toEqual({ resourceId: "res-1", sourceSaved: false, regions: [REGION], port: "8080" });
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
});

test("a draft reloaded right after its service was created saves the source next", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = { resourceId: "res-1", sourceSaved: false, buildId: undefined };
	const { api } = await renderService(fixture(), draft);
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
	expect(api.requests(GitHubService, "setSource")).toHaveLength(1);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
});

test("a service deleted since an earlier attempt is created again", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = { resourceId: "res-gone", sourceSaved: false, buildId: undefined };
	const service = fixture();
	service.api.on(GitHubService, {
		getSource: (request) => {
			if (request.resourceId === "res-gone") throw new ConnectError("resource not found", Code.NotFound);
			return { revision: 5n };
		},
	});
	const { api } = await renderService(service, draft);
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("no longer exists");
	expect((JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[])[0]?.progress).toEqual({
		resourceId: undefined,
		sourceSaved: false,
		buildId: undefined,
	});
	await page.getByRole("button", { name: /^Deploy shop$/ }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
});

test("while a retry is pending the form is locked except a source that is not saved yet", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		setSource: () => {
			throw new ConnectError("branch main does not exist", Code.NotFound);
		},
	});
	await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.element(page.getByRole("button", { name: "Retry deployment", exact: true })).toBeVisible();
	await expect.element(field("Name")).toBeDisabled();
	expect(field("Port").element().closest("[inert]")).not.toBeNull();
	const branch = page.getByRole("button", { name: "Branch", exact: true });
	await expect.element(branch).toBeEnabled();
	expect(branch.element().closest("[inert]")).toBeNull();
});

test("a repository outside the loaded list is picked by typing OWNER/REPO and kept when it is not listed", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		resolveRepository: (request) => ({
			repository: { fullName: request.repository, defaultBranch: "trunk", installationId: 7n },
		}),
	});
	const { api } = await renderService(service, repositoryDraft());
	await page.getByRole("button", { name: "Repository", exact: true }).click();
	await page.getByRole("combobox", { name: "Search repositories" }).fill("acme/elsewhere");
	await page.getByRole("option", { name: "Use acme/elsewhere" }).click();
	await expect
		.poll(() => api.requests(GitHubService, "resolveRepository"))
		.toMatchObject([{ repository: "acme/elsewhere" }]);
	await expect
		.element(page.getByRole("button", { name: "Repository", exact: true }))
		.toHaveTextContent("acme/elsewhere");
	await expect.element(page.getByRole("button", { name: "Branch", exact: true })).toHaveTextContent("trunk");
});

test("a very long repository list stops loading at its cap and says so", async () => {
	const service = fixture();
	let pages = 0;
	service.api.on(GitHubService, {
		listRepositories: () => {
			pages += 1;
			return {
				repositories: [{ fullName: `acme/r${pages}`, defaultBranch: "main", installationId: 7n }],
				nextPageToken: "more",
			};
		},
	});
	await renderService(service, repositoryDraft());
	await expect.poll(() => pages).toBe(30);
	await page.getByRole("button", { name: "Repository", exact: true }).click();
	await page.getByRole("combobox", { name: "Search repositories" }).fill("nothing-like-this");
	await expect.element(page.getByText("The list is too long to load in full.")).toBeVisible();
	expect(pages).toBe(30);
});

test("clicking the field's label closes the open repository list instead of reopening it", async () => {
	await renderService(fixture(), repositoryDraft());
	await page.getByRole("button", { name: "Repository", exact: true }).click();
	await expect.element(page.getByRole("option", { name: /acme\/web/ })).toBeVisible();
	await page.getByRole("group").getByText("Repository", { exact: true }).click();
	await expect.element(page.getByRole("option", { name: /acme\/web/ })).not.toBeInTheDocument();
});

test("a draft whose repository was chosen in the dialog shows it collapsed and opens it to edit", async () => {
	const { api } = await renderService(fixture(), repositoryDraft({ source: CHOSEN }));
	await expect.element(summary()).toMatchTextContent("acme/web on main");
	await expect.element(field("Folder")).not.toBeInTheDocument();
	await summary().click();
	await expect.element(field("Folder")).toBeVisible();
	const branch = page.getByRole("button", { name: "Branch", exact: true });
	await branch.click();
	await page.getByRole("option", { name: "dev" }).click();
	await expect.element(summary()).toMatchTextContent("acme/web on dev");
	await deploy().click();
	await expect.poll(() => api.requests(GitHubService, "setSource")).toMatchObject([{ branch: "dev" }]);
});

test("a draft without a complete repository shows the fields open", async () => {
	await renderService(fixture(), repositoryDraft());
	await expect.element(field("Folder")).toBeVisible();
});

test("a draft whose folder is invalid shows the fields open with the problem", async () => {
	await renderService(fixture(), repositoryDraft({ source: { ...CHOSEN, folder: "/x" } }));
	await expect.element(field("Folder")).toBeVisible();
	await deploy().click();
	await expect.element(page.getByText("The folder must be relative to the repository").first()).toBeVisible();
});

test("deploying while the collapsed repository has a bad folder reopens it with the problem", async () => {
	await renderService(fixture(), repositoryDraft({ source: CHOSEN }));
	await summary().click();
	await field("Folder").fill("/x");
	await summary().click();
	await expect.element(field("Folder")).not.toBeInTheDocument();
	await deploy().click();
	await expect.element(field("Folder")).toBeVisible();
	await expect.element(page.getByText("The folder must be relative to the repository").first()).toBeVisible();
});

test("a repository that cannot be saved opens so it can be changed", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		setSource: () => {
			throw new ConnectError("branch main does not exist", Code.NotFound);
		},
	});
	await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn't save the repository");
	await expect.element(page.getByRole("button", { name: "Branch", exact: true })).toBeVisible();
});

/** A service whose first deployment is refused because its region is full. */
async function failedFirstDeploy(
	draft = repositoryDraft({ source: CHOSEN }),
	prepare: (service: ReturnType<typeof fixture>) => void = () => undefined,
) {
	const service = fixture();
	prepare(service);
	service.state.fullRegions = [REGION];
	const rendered = await renderService(service, draft);
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Region is full");
	return { ...rendered, service };
}

/** A service whose first deployment reaches the server and whose reply is lost. */
async function lostFirstReply(draft = repositoryDraft({ source: CHOSEN })) {
	const service = fixture();
	service.api.loseReplies(DeploymentService, "createDeployment");
	const rendered = await renderService(service, draft);
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("may have been deployed");
	return { ...rendered, service };
}

async function moveToEast() {
	await page.getByRole("button", { name: `${EAST} degraded`, exact: true }).click();
	await page.getByRole("button", { name: REGION, exact: true }).click();
}

const sentKeys = (api: FakeApi) => api.requests(DeploymentService, "createDeployment").map((r) => r.idempotencyKey);

const savedDrafts = () => JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[];

const openedResource = async (router: { state: { location: { pathname: string } } }) => {
	await expect.poll(() => router.state.location.pathname).toContain("res-1");
};

test("after a failed first deployment other regions can be picked and the retry deploys there", async () => {
	const { api, service } = await failedFirstDeploy();
	await moveToEast();
	await retry().click();
	await expect.poll(() => service.state.log).toEqual(["updateResource", "createDeployment"]);
	const updates = api.requests(ResourceService, "updateResource");
	expect(updates).toHaveLength(1);
	expect(updates[0]).toMatchObject({ resourceId: "res-1", environmentId: "env-1", revision: 1n });
	expect(Object.keys(updates[0]?.regions?.targets ?? {})).toEqual([EAST]);
	const sent = api.requests(DeploymentService, "createDeployment");
	expect(sent.map((request) => request.regions)).toEqual([[REGION], [EAST]]);
	expect(sent[1]?.idempotencyKey).not.toBe(sent[0]?.idempotencyKey);
	expect(service.state.deployment.placements.map((placement) => placement.region)).toEqual([EAST]);
});

test("a retry after a full region sends a new request and saves no regions", async () => {
	const { api, service } = await failedFirstDeploy();
	service.state.fullRegions = [];
	await retry().click();
	await expect.poll(() => service.state.log).toEqual(["createDeployment"]);
	const [first, second] = sentKeys(api);
	expect(first).toBeTruthy();
	expect(second).not.toBe(first);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(0);
});

test("a retry after a lost deployment reply resends the same request and finishes the deploy", async () => {
	const { api, service, router } = await lostFirstReply();
	await retry().click();
	await openedResource(router);
	const [first, second] = api.requests(DeploymentService, "createDeployment");
	expect(second).toEqual(first);
	expect(service.state.log).toEqual(["createDeployment"]);
	expect(service.state.deployment.id).toBe("dep-created");
});

test("a lost deployment reply, then other regions, makes one deployment and then saves the regions", async () => {
	const { api, service, router } = await lostFirstReply();
	await moveToEast();
	await retry().click();
	await openedResource(router);
	expect(sentKeys(api)).toHaveLength(2);
	expect(sentKeys(api)[1]).toBe(sentKeys(api)[0]);
	expect(service.state.log).toEqual(["createDeployment", "updateResource"]);
	expect(Object.keys(api.requests(ResourceService, "updateResource")[0]?.regions?.targets ?? {})).toEqual([EAST]);
});

test("defaults that changed after a lost reply do not change the request that is resent", async () => {
	const { api, service, unmount } = await lostFirstReply();
	const reloaded = savedDrafts()[0];
	if (reloaded === undefined) throw new Error("The draft was not stored");
	await unmount();
	const defaults = config.serviceDefaults;
	defaults.cpu = "0.5";
	try {
		await renderService(service, reloaded);
		await retry().click();
		await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
		const [first, second] = api.requests(DeploymentService, "createDeployment");
		expect(second).toEqual(first);
		await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
		expect(service.state.log).toEqual(["createDeployment"]);
	} finally {
		defaults.cpu = "0.25";
	}
});

test("a retry after a lost region save reads the stored regions and goes on to deploy", async () => {
	const { api, service } = await failedFirstDeploy();
	api.loseReplies(ResourceService, "updateResource");
	await moveToEast();
	await retry().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("couldn't save the regions");
	await retry().click();
	await expect.poll(() => service.state.log).toEqual(["updateResource", "createDeployment"]);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "getResource").length).toBeGreaterThanOrEqual(2);
	expect(service.state.deployment.placements.map((placement) => placement.region)).toEqual([EAST]);
});

test("a reloaded draft shows the address its service stores", async () => {
	const draft = repositoryDraft({ source: CHOSEN, isPublic: true, subdomain: "shop-live", appDomain: DOMAIN });
	const { service, unmount } = await failedFirstDeploy(draft);
	const reloaded = savedDrafts()[0];
	if (reloaded === undefined) throw new Error("The draft was not stored");
	expect(reloaded.progress?.pending).toBeUndefined();
	// The service stores its address, so the reloaded form shows it without the draft's own copy.
	const { subdomain, appDomain, ...edits } = reloaded.edits;
	expect([subdomain, appDomain]).toEqual(["shop-live", DOMAIN]);
	await unmount();
	await renderService(service, { ...reloaded, edits });
	await expect.element(page.getByText("shop-live", { exact: false }).first()).toBeVisible();
	service.state.fullRegions = [];
	await retry().click();
	await expect.poll(() => service.state.log).toEqual(["createDeployment"]);
});

test("a service whose address cannot be read holds the retry and says why", async () => {
	const { service, unmount } = await failedFirstDeploy();
	const reloaded = savedDrafts()[0];
	if (reloaded === undefined) throw new Error("The draft was not stored");
	await unmount();
	service.api.on(ResourceService, {
		getResource: () => {
			throw new ConnectError("the database is down", Code.Unavailable);
		},
	});
	await renderService(service, reloaded);
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn't read the service's address");
	await expect.element(retry()).toBeDisabled();
});

test("regions that do not serve the service's address are refused and the error is shown", async () => {
	const draft = repositoryDraft({ source: CHOSEN, isPublic: true, subdomain: "shop-live", appDomain: DOMAIN });
	const { api } = await failedFirstDeploy(draft, (service) => {
		service.api.on(ResourceService, {
			updateResource: () => {
				throw new ConnectError(`The address shop-live.${DOMAIN} is not served in ${EAST}`, Code.FailedPrecondition);
			},
		});
	});
	await moveToEast();
	await retry().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent(`is not served in ${EAST}`);
	expect(api.requests(DeploymentService, "createDeployment").some((r) => r.regions.includes(EAST))).toBe(false);
});

test("the regions are locked while an attempt runs and the other sections stay locked after it fails", async () => {
	const release = { deploymentId: "dep-created" };
	let held: Held<typeof release> | undefined;
	let attempts = 0;
	const { api } = await failedFirstDeploy(undefined, (service) => {
		held = service.api.hold();
		service.api.on(DeploymentService, {
			createDeployment: async () => {
				attempts += 1;
				if (attempts === 1) throw new ConnectError("region is full", Code.ResourceExhausted);
				if (held === undefined) throw new Error("No held response");
				return await held.response;
			},
		});
	});
	const regions = () => page.getByRole("group", { name: "Regions" }).element();
	expect(regions().closest("[inert]")).toBeNull();
	expect(field("Port").element().closest("[inert]")).not.toBeNull();
	await retry().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(regions().closest("[inert]")).not.toBeNull();
	held?.release(release);
});

test("a second tab on the same draft resends the request the first tab left pending", async () => {
	const { api, router } = await renderService(fixture(), repositoryDraft({ source: CHOSEN }));
	const request = create(CreateDeploymentRequestSchema, {
		resourceId: "res-1",
		environmentId: "env-1",
		regions: [REGION],
		idempotencyKey: "first-tab-key",
		spec: {
			spec: {
				case: "service",
				value: { build: { type: "dockerfile", buildId: "build-1" }, regions: { [REGION]: { cpu: "0.25" } } },
			},
		},
	});
	// The other tab moved the draft on after this one loaded it.
	const [other] = savedDrafts();
	if (other === undefined) throw new Error("The draft was not stored");
	other.progress = {
		resourceId: "res-1",
		sourceSaved: true,
		buildId: "build-1",
		pending: toJson(CreateDeploymentRequestSchema, request),
	};
	localStorage.setItem(key, JSON.stringify([other]));
	await deploy().click();
	await openedResource(router);
	expect(sentKeys(api)).toEqual(["first-tab-key"]);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("retrying for a service deleted since an earlier attempt drops its pending request and creates it again", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = {
		resourceId: "res-gone",
		sourceSaved: true,
		buildId: "build-1",
		pending: toJson(
			CreateDeploymentRequestSchema,
			create(CreateDeploymentRequestSchema, { resourceId: "res-gone", idempotencyKey: "old-key" }),
		),
	};
	const service = fixture();
	const gone = () => {
		throw new ConnectError("resource not found", Code.NotFound);
	};
	service.api.on(ResourceService, {
		getResource: (request) => {
			if (request.key.case === "resourceId" && request.key.value === "res-gone") return gone();
			return { resource: undefined };
		},
	});
	service.api.on(DeploymentService, { createDeployment: gone });
	const { api } = await renderService(service, draft);
	await expect.element(retry()).toBeEnabled();
	await retry().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("no longer exists");
	expect(savedDrafts()[0]?.progress).toEqual({ resourceId: undefined, sourceSaved: false, buildId: undefined });
	await deploy().click();
	await expect.poll(() => api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(sentKeys(api)).toEqual(["old-key"]);
});

test("an attempt waits for another tab's attempt on the same draft and resends what it left pending", async () => {
	const { api, router } = await renderService(fixture(), repositoryDraft({ source: CHOSEN }));
	const request = create(CreateDeploymentRequestSchema, {
		resourceId: "res-1",
		environmentId: "env-1",
		regions: [REGION],
		idempotencyKey: "first-tab-key",
		spec: {
			spec: {
				case: "service",
				value: { build: { type: "dockerfile", buildId: "build-1" }, regions: { [REGION]: { cpu: "0.25" } } },
			},
		},
	});
	const [draft] = savedDrafts();
	if (draft === undefined) throw new Error("The draft was not stored");
	let finishOtherTab: () => void = () => undefined;
	const otherTab = new Promise<void>((resolve) => {
		finishOtherTab = resolve;
	});
	let holding: () => void = () => undefined;
	const held = new Promise<void>((resolve) => {
		holding = resolve;
	});
	void navigator.locks.request(`${key}:${draft.id}`, async () => {
		holding();
		await otherTab;
	});
	await held;
	await deploy().click();
	await expect.element(deploy()).toBeDisabled();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
	// The other tab's attempt finishes: its service, build and pending request are stored.
	draft.progress = {
		resourceId: "res-1",
		sourceSaved: true,
		buildId: "build-1",
		pending: toJson(CreateDeploymentRequestSchema, request),
	};
	localStorage.setItem(key, JSON.stringify([draft]));
	finishOtherTab();
	await openedResource(router);
	expect(sentKeys(api)).toEqual(["first-tab-key"]);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("nothing is sent when the pending request cannot be stored", async () => {
	const { api } = await renderService(fixture(), repositoryDraft({ source: CHOSEN }));
	const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
		throw new DOMException("full", "QuotaExceededError");
	});
	try {
		await deploy().click();
		await expect
			.element(page.getByRole("alert"))
			.toMatchTextContent("Couldn't save the deploy request in this browser; free up site storage and retry");
		expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	} finally {
		write.mockRestore();
	}
});

test("a service deleted before its build started is created again on retry", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = { resourceId: "res-gone", sourceSaved: true, buildId: undefined };
	const service = fixture();
	const gone = () => {
		throw new ConnectError("resource not found", Code.NotFound);
	};
	service.api.on(ResourceService, { getResource: gone });
	service.api.on(BuildService, { createGitHubBuild: gone });
	await renderService(service, draft);
	await retry().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("no longer exists");
	expect(savedDrafts()[0]?.progress).toEqual({ resourceId: undefined, sourceSaved: false, buildId: undefined });
	await expect.element(deploy()).toBeEnabled();
});

/** A repository draft whose port nobody has edited. */
function undecidedDraft(source: SourceForm = EMPTY_SOURCE): ServiceDraft {
	return { ...repositoryDraft(), edits: { source, isPublic: false } };
}

/** The ports the created service and its deployments were sent with. */
function sentPorts(api: FakeApi) {
	const created = api.requests(ResourceService, "createResource").map(({ spec }) => spec?.spec);
	const deployed = api.requests(DeploymentService, "createDeployment").map(({ spec }) => spec?.spec);
	return {
		created: created.map((spec) => (spec?.case === "service" ? spec.value.routing?.port : null)),
		deployed: deployed.map((spec) => (spec?.case === "service" ? spec.value.port : null)),
	};
}

test("the port defaults to the one the Dockerfile exposes and follows the source until it is edited", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		getExposedPort: ({ branch, dockerfilePath }) => ({
			port: dockerfilePath === "deploy/Dockerfile" ? 9000 : branch === "dev" ? 3001 : 3000,
		}),
	});
	const { api } = await renderService(service, undecidedDraft());
	expect(api.requests(GitHubService, "getExposedPort")).toHaveLength(0);
	await pickRepository("acme/web");
	await expect.element(field("Port")).toHaveValue("3000");
	await expect.element(field("Port")).toHaveAccessibleDescription("From the Dockerfile");
	await page.getByRole("button", { name: "Branch", exact: true }).click();
	await page.getByRole("option", { name: "dev" }).click();
	await expect.element(field("Port")).toHaveValue("3001");
	await field("Dockerfile path").fill("deploy/Dockerfile");
	await expect.element(field("Port")).toHaveValue("9000");
	expect(api.requests(GitHubService, "getExposedPort").at(-1)).toMatchObject({
		workspaceId: "wks-1",
		repository: "acme/web",
		branch: "dev",
		folder: ".",
		dockerfilePath: "deploy/Dockerfile",
	});
	await field("Port").fill("4000");
	await expect.element(field("Port")).toHaveAccessibleDescription("");
	await field("Dockerfile path").fill("");
	await deploy().click();
	await expect.poll(() => sentPorts(api)).toEqual({ created: [4000], deployed: [4000] });
});

test("emptying the port the Dockerfile exposes deploys a worker", async () => {
	const service = fixture();
	service.api.on(GitHubService, { getExposedPort: () => ({ port: 3000 }) });
	const { api } = await renderService(service, undecidedDraft(CHOSEN));
	await expect.element(field("Port")).toHaveValue("3000");
	await expect.element(page.getByText("Clear the port to run a worker", { exact: false })).toBeVisible();
	await field("Port").fill("");
	await expect.element(page.getByText("Without a port, this runs as a worker", { exact: false })).toBeVisible();
	await expect.element(page.getByText("Clear the port to run a worker", { exact: false })).not.toBeInTheDocument();
	await deploy().click();
	await expect.poll(() => sentPorts(api)).toEqual({ created: [undefined], deployed: [undefined] });
});

test("a deploy waits for the exposed port and keeps one typed meanwhile", async () => {
	const service = fixture();
	const held = service.api.hold<{ port: number }>();
	service.api.on(GitHubService, { getExposedPort: async () => await held.response });
	await renderService(service, undecidedDraft(CHOSEN));
	const reading = page.getByText("Reading the port from the Dockerfile…");
	await expect.element(reading).toBeVisible();
	await expect.element(deploy()).toBeDisabled();
	await field("Port").fill("4000");
	await expect.element(deploy()).toBeEnabled();
	await expect.element(reading).not.toBeInTheDocument();
	held.release({ port: 3000 });
	await expect.element(field("Port")).toHaveValue("4000");
});

test("a Dockerfile that cannot be read says so and leaves the service deployable", async () => {
	const service = fixture();
	service.api.on(GitHubService, {
		getExposedPort: () => {
			throw new ConnectError("github is down", Code.Internal);
		},
	});
	const { api } = await renderService(service, undecidedDraft(CHOSEN));
	await expect.poll(() => api.requests(GitHubService, "getExposedPort")).toHaveLength(1);
	await expect.element(page.getByText("Couldn't read the port from the Dockerfile.")).toBeVisible();
	await expect.element(deploy()).toBeEnabled();
	await expect.element(field("Port")).toHaveValue("");
});

test.each([
	["3000", 3000],
	["", undefined],
])("a retry keeps the port %j the service was created with when the Dockerfile exposes another", async (port, sent) => {
	const draft = undecidedDraft(CHOSEN);
	draft.progress = { resourceId: "res-1", sourceSaved: true, buildId: "build-1", port };
	const service = fixture();
	service.api.on(GitHubService, { getExposedPort: () => ({ port: 5000 }) });
	const { api } = await renderService(service, draft);
	await expect.element(field("Port")).toHaveValue(port);
	await retry().click();
	await expect.poll(() => sentPorts(api).deployed).toEqual([sent]);
	expect(api.requests(GitHubService, "getExposedPort")).toHaveLength(0);
});

test("the port of a container image defaults to the one the image exposes", async () => {
	const service = fixture();
	service.api.on(DeploymentService, {
		resolveImage: ({ image }) => ({
			image: `${image}@sha256:${"a".repeat(64)}`,
			port: image.endsWith(":2") ? 9090 : 80,
		}),
	});
	const { api } = await renderService(service, makeDraft({ isPublic: false }));
	await expect.element(field("Port")).toHaveValue("80");
	await expect.element(field("Port")).toHaveAccessibleDescription("From the image");
	await field("Container image").fill("ghcr.io/acme/shop:2");
	await expect.element(field("Port")).toHaveValue("9090");
	await deploy().click();
	await expect.poll(() => sentPorts(api)).toEqual({ created: [9090], deployed: [9090] });
	expect(api.requests(GitHubService, "getExposedPort")).toHaveLength(0);
});

test("opening a draft again reads its Dockerfile again without holding the deploy", async () => {
	const service = fixture();
	const held = service.api.hold<{ port: number }>();
	let reads = 0;
	service.api.on(GitHubService, {
		getExposedPort: async () => {
			reads += 1;
			return reads === 1 ? { port: 3000 } : await held.response;
		},
	});
	const { router } = await renderService(service, undecidedDraft(CHOSEN));
	await expect.element(field("Port")).toHaveValue("3000");
	const { pathname, search } = router.state.location;
	await page.getByRole("button", { name: "Close", exact: true }).click();
	await expect.element(field("Port")).not.toBeInTheDocument();
	await router.navigate(`${pathname}${search}`);
	await expect.element(field("Port")).toHaveValue("3000");
	await expect.poll(() => reads).toBe(2);
	await expect.element(deploy()).toBeEnabled();
	held.release({ port: 3001 });
	await expect.element(field("Port")).toHaveValue("3001");
});

test("a port filled in while its field has focus keeps the focus, and the field stays clickable", async () => {
	const service = fixture();
	const held = service.api.hold<{ port: number }>();
	service.api.on(GitHubService, { getExposedPort: async () => await held.response });
	await renderService(service, undecidedDraft(CHOSEN));
	await field("Port").click();
	held.release({ port: 3000 });
	await expect.element(field("Port")).toHaveValue("3000");
	await expect.element(field("Port")).toHaveFocus();
	await field("Name").click();
	await field("Port").click();
	await expect.element(field("Port")).toHaveFocus();
});

test("a repository without a Dockerfile path takes one start command", async () => {
	const base = fixture();
	const { api } = base;
	const source = { installationId: "7", repository: "acme/web", branch: "main", folder: ".", dockerfilePath: "" };
	await renderService(base, repositoryDraft({ source }));
	const row = page.getByRole("button", { name: /^Start command/ });
	await expect.element(row).toMatchTextContent("Detected during the build");
	await row.click();
	await expect.element(field("Start command")).toHaveAttribute("placeholder", "Detected during the build");
	await field("Start command").fill("npm run serve");
	await expect.element(row).toMatchTextContent("npm run serve");
	await deploy().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec.value).toMatchObject({
		command: [],
		args: ["npm run serve"],
	});
});

test("a repository with a Dockerfile path keeps the command and arguments", async () => {
	const source = {
		installationId: "7",
		repository: "acme/web",
		branch: "main",
		folder: ".",
		dockerfilePath: "Dockerfile",
	};
	await renderService(fixture(), repositoryDraft({ source }));
	const row = page.getByRole("button", { name: /^Start command/ });
	await expect.element(row).toMatchTextContent("Image default");
	await row.click();
	await expect.element(page.getByRole("group", { name: "Arguments", exact: true })).toBeVisible();
	await expect.element(field("Start command")).not.toBeInTheDocument();
});

test("a retry after the build failed builds again and deploys the new build", async () => {
	const draft = repositoryDraft({ source: CHOSEN });
	draft.progress = { resourceId: "res-1", sourceSaved: true, buildId: "build-failed" };
	const service = fixture();
	service.api.on(BuildService, { getBuild: () => ({ build: githubBuild(BuildStatus.FAILED) }) });
	const { api } = await renderService(service, draft);
	await retry().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
	const spec = api.requests(DeploymentService, "createDeployment")[0]?.spec?.spec;
	expect(spec?.case === "service" && spec.value.build).toMatchObject({ buildId: "build-1" });
});

test("a deployment refused for a variable can be corrected and retried", async () => {
	const service = fixture();
	let attempts = 0;
	service.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("unknown secret: TOKEN", Code.FailedPrecondition);
			return { deploymentId: "dep-created" };
		},
	});
	const vars = [{ id: "v1", key: "API_TOKEN", value: "${{ secrets.TOKEN }}" }];
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN, vars }));
	await deploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Unknown secret");
	await page.getByRole("button", { name: /^Variables/ }).click();
	await field("Value of API_TOKEN").fill("plain");
	await retry().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	const spec = api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec;
	expect(spec?.case === "service" && spec.value.env).toEqual({ API_TOKEN: "plain" });
});

test("Variables and Start command stay locked after a lost reply", async () => {
	await lostFirstReply();
	for (const name of [/^Variables/, /^Start command/]) {
		expect(page.getByRole("button", { name }).element().closest("[inert]")).not.toBeNull();
	}
});
