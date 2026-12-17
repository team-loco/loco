import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import type { DraftEdits, ServiceDraft } from "@/lib/drafts";
import { EMPTY_SOURCE } from "@/lib/github-source";
import {
	DOMAIN,
	draft as makeDraft,
	EAST,
	env,
	key,
	REGION,
	renderService,
	serviceFixture,
} from "../scaling/service-fixture";
import { githubBuild } from "./github-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy shop", exact: true });

/** What the fake API holds for the service: its saved regions and revision, its address, and whether it runs. */
interface Stored {
	regions: string[];
	revision: bigint;
	address: { subdomainLabel: string; appDomain: string } | undefined;
	running: boolean;
}

function fixture() {
	const base = serviceFixture();
	const stored: Stored = { regions: [], revision: 1n, address: undefined, running: false };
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
			getSource: () => ({ revision: 5n }),
			setSource: (request) => ({ source: { repository: request.repository, branch: request.branch }, revision: 6n }),
		})
		.on(BuildService, {
			createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
		})
		.on(ResourceService, {
			createResource: (request) => {
				const spec = request.spec?.spec;
				stored.regions = spec?.case === "service" ? Object.keys(spec.value.regions) : [];
				const domain = request.domain;
				stored.address =
					domain === undefined
						? undefined
						: { subdomainLabel: domain.subdomain ?? "", appDomain: domain.appDomain ?? "" };
				return { resourceId: "res-1" };
			},
			getResource: (request) => {
				if (request.key.case !== "resourceId") throw new ConnectError("resource not found", Code.NotFound);
				const { address } = stored;
				return {
					resource: {
						id: "res-1",
						domains:
							address === undefined
								? []
								: [{ environmentId: env.id, domain: `${address.subdomainLabel}.${address.appDomain}`, ...address }],
						environments: [
							{
								environmentId: env.id,
								revision: stored.revision,
								spec: {
									spec: {
										case: "service",
										value: { regions: Object.fromEntries(stored.regions.map((r) => [r, { enabled: true }])) },
									},
								},
							},
						],
						environmentStatuses: stored.running ? [{ environmentId: env.id }] : [],
					},
				};
			},
			updateResource: (request) => {
				if (request.revision !== stored.revision) {
					throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
				}
				const targets = Object.entries(request.regions?.targets ?? {});
				stored.regions = targets.filter(([, target]) => target.enabled).map(([region]) => region);
				stored.revision += 1n;
				return { resourceId: "res-1" };
			},
		})
		.on(DeploymentService, {
			createDeployment: () => {
				stored.running = true;
				return { deploymentId: "dep-created" };
			},
		});
	return { ...base, stored };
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
		checkDomainAvailability: () => ({ isAvailable: service.stored.address === undefined }),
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
	expect(stored[0]?.progress).toEqual({ resourceId: "res-1", sourceSaved: false, regions: [REGION] });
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
	expect(page.getByRole("button", { name: "Branch", exact: true }).element().closest("[inert]")).toBeNull();
	await expect.element(page.getByRole("button", { name: "Branch", exact: true })).toBeEnabled();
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

const regionCard = (region: string) => page.getByRole("button", { name: new RegExp(`^${region}`) });

/** Moves the chosen regions from one region to another. */
async function moveRegion(from: string, to: string) {
	await regionCard(to).click();
	await regionCard(from).click();
	await expect.element(regionCard(from)).toHaveAttribute("aria-pressed", "false");
}

const noCapacity = () => new ConnectError("no capacity", Code.ResourceExhausted);

const draftsLeft = () => (JSON.parse(localStorage.getItem(key) ?? "[]") as ServiceDraft[]).length;

test("the regions lock only while an attempt runs, and a retry saves the ones chosen since before it deploys there", async () => {
	const service = fixture();
	const first = service.api.hold<{ deploymentId: string }>();
	const savedAtDeploy: string[][] = [];
	service.api.on(DeploymentService, {
		createDeployment: async () => {
			savedAtDeploy.push([...service.stored.regions]);
			if (savedAtDeploy.length === 1) return await first.response;
			service.stored.running = true;
			return { deploymentId: "dep-created" };
		},
	});
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(regionCard(EAST).element().closest("[inert]")).not.toBeNull();
	first.fail(noCapacity());
	await expect.element(retry()).toBeEnabled();
	expect(regionCard(EAST).element().closest("[inert]")).toBeNull();
	await moveRegion(REGION, EAST);
	await retry().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(Object.keys(update?.regions?.targets ?? {})).toEqual([EAST]);
	expect(update?.regions?.targets[EAST]?.enabled).toBe(true);
	expect(update?.revision).toBe(1n);
	expect(savedAtDeploy).toEqual([[REGION], [EAST]]);
	expect(api.requests(DeploymentService, "createDeployment")[1]?.regions).toEqual([EAST]);
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
});

test("a retry whose regions cannot serve the reserved address shows the refusal and deploys nothing", async () => {
	const service = publicService();
	service.api.on(DeploymentService, {
		createDeployment: () => {
			throw noCapacity();
		},
	});
	const refusal = `a cluster the service deploys to does not serve the domain: shop.${DOMAIN} is under ${DOMAIN}, which east (${EAST}) does not serve`;
	service.api.on(ResourceService, {
		updateResource: () => {
			throw new ConnectError(refusal, Code.FailedPrecondition);
		},
	});
	const { api } = await renderService(service, repositoryDraft({ isPublic: true, source: CHOSEN }));
	await deploy().click();
	await expect.element(retry()).toBeEnabled();
	await moveRegion(REGION, EAST);
	await expect.element(page.getByRole("button", { name: `App domain: ${DOMAIN}`, exact: true })).toBeVisible();
	await retry().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent(
			`Loco couldn't save the regions: A cluster the service deploys to does not serve the domain: shop.${DOMAIN}`,
		);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
});

test("a reloaded draft whose address edits were lost shows the address the service reserved", async () => {
	const service = publicService();
	service.stored.address = { subdomainLabel: "storefront", appDomain: DOMAIN };
	service.stored.regions = [REGION];
	const draft = repositoryDraft({ isPublic: true, source: CHOSEN });
	draft.progress = { resourceId: "res-1", sourceSaved: true, buildId: "build-1" };
	await renderService(service, draft);
	await expect.element(field("Subdomain")).toHaveValue("storefront");
	await expect.element(page.getByRole("button", { name: `App domain: ${DOMAIN}`, exact: true })).toBeVisible();
});

test.each([
	{ name: "the same regions", move: false },
	{ name: "other regions", move: true },
])("a retry after a lost first-deploy answer with $name deploys only once", async ({ move }) => {
	const service = fixture();
	service.api.loseReply(DeploymentService, "createDeployment");
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent("The service was created and may have been deployed. Check it before deploying again.");
	if (move) await moveRegion(REGION, EAST);
	await retry().click();
	await expect.poll(draftsLeft).toBe(0);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(move ? 1 : 0);
	expect(service.stored.regions).toEqual(move ? [EAST] : [REGION]);
});

test("a retry after a lost save answer saves the regions chosen again and deploys", async () => {
	const service = fixture();
	let attempts = 0;
	service.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw noCapacity();
			service.stored.running = true;
			return { deploymentId: "dep-created" };
		},
	});
	service.api.loseReply(ResourceService, "updateResource");
	const { api } = await renderService(service, repositoryDraft({ source: CHOSEN }));
	await deploy().click();
	await expect.element(retry()).toBeEnabled();
	await moveRegion(REGION, EAST);
	await retry().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("Loco couldn't save the regions");
	expect(service.stored.regions).toEqual([EAST]);
	await moveRegion(EAST, REGION);
	await retry().click();
	await expect.poll(draftsLeft).toBe(0);
	const updates = api.requests(ResourceService, "updateResource");
	expect(updates.map((u) => [Object.keys(u.regions?.targets ?? {}), u.revision])).toEqual([
		[[EAST], 1n],
		[[REGION], 2n],
	]);
	expect(api.requests(DeploymentService, "createDeployment").map((d) => d.regions)).toEqual([[REGION], [REGION]]);
});
