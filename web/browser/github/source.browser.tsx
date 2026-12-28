import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { SourceSchema } from "@gen/loco/github/v1/github_pb";
import { ResourceService, RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";
import { Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { BuildStatus, CreateGitHubBuildResponseSchema } from "@gen/loco/build/v1/build_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";
import { cleanup } from "vitest-browser-react";

import { toast } from "@/lib/toast";
import { openGroup } from "../fixture";
import { discard, renderResource, save, settingsFixture } from "../settings/settings-fixture";

import {
	BuildService,
	COMMIT,
	DeploymentService,
	GitHubService,
	githubApi,
	githubBuild,
	renderSource,
	SAVED,
	unavailable,
} from "./github-fixture";

const HINT = "Build this service from a repository on GitHub.";

const deployLatest = () => page.getByRole("button", { name: "Deploy latest", exact: true });

test("the saved source shows its repository, branch, folder, builder and last built commit", async () => {
	const { api } = githubApi({ builds: [githubBuild()] });
	await renderSource(api);
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(page.getByText("main", { exact: true }).first()).toBeVisible();
	await expect.element(page.getByText("Dockerfile in the folder, else Railpack")).toBeVisible();
	await expect.element(page.getByText("0123456", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Fix the login redirect")).toBeVisible();
});

test("a GitHub build that is still downloading its source says so", async () => {
	const { api } = githubApi({ builds: [githubBuild(BuildStatus.AWAITING_UPLOAD)] });
	await renderSource(api);
	await expect.element(page.getByText("Fetching source", { exact: true })).toBeVisible();
});

const autoDeploy = () => page.getByRole("switch", { name: "Auto-deploy", exact: true });

test("the auto-deploy switch is off when the saved source has it off", async () => {
	await renderSource(githubApi({ source: create(SourceSchema, { ...SAVED, autoDeploy: false }) }).api);
	await expect.element(autoDeploy()).not.toBeChecked();
});

test("turning auto-deploy off saves only that change and keeps it off", async () => {
	const { api } = githubApi();
	await renderSource(api);
	await expect.element(autoDeploy()).toBeChecked();
	await autoDeploy().click();
	await expect.poll(() => api.requests(GitHubService, "getSource")).toHaveLength(2);
	expect(api.requests(GitHubService, "setSource")).toMatchObject([
		{
			revision: 3n,
			repository: "acme/web",
			branch: "main",
			folder: ".",
			autoDeploy: false,
		},
	]);
	expect(api.requests(GitHubService, "setSource")[0]?.dockerfilePath).toBeUndefined();
	await autoDeploy().click();
	await expect.poll(() => api.requests(GitHubService, "setSource")).toHaveLength(2);
	expect(api.requests(GitHubService, "setSource")[1]).toMatchObject({
		revision: 4n,
		autoDeploy: true,
	});
	await expect.element(autoDeploy()).toBeChecked();
});

test("a failed auto-deploy save shows the error and restores the switch", async () => {
	const { api } = githubApi();
	api.on(GitHubService, {
		setSource: () => {
			throw new ConnectError("the database is down", Code.Unavailable);
		},
	});
	await renderSource(api);
	await autoDeploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("The database is down.");
	await expect.element(autoDeploy()).toBeChecked();
});

test("a revision conflict on the auto-deploy switch shows the notice, reloads and shows the saved value", async () => {
	const { api, state } = githubApi();
	api.on(GitHubService, {
		setSource: () => {
			state.source = create(SourceSchema, { ...SAVED, autoDeploy: false });
			state.revision = 9n;
			throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
		},
	});
	await renderSource(api);
	await autoDeploy().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("The source changed after you opened it.");
	await expect.poll(() => api.requests(GitHubService, "getSource").length).toBeGreaterThan(1);
	await expect.element(autoDeploy()).not.toBeChecked();
});

test("Edit and Disconnect wait while the auto-deploy save is in flight", async () => {
	const { api } = githubApi();
	const held = api.hold<{ source: typeof SAVED; revision: bigint }>();
	api.on(GitHubService, { setSource: async () => await held.response });
	await renderSource(api);
	await autoDeploy().click();
	await expect.element(page.getByRole("button", { name: "Edit", exact: true })).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Disconnect", exact: true })).toBeDisabled();
	held.release({ source: SAVED, revision: 4n });
	await expect.element(page.getByRole("button", { name: "Edit", exact: true })).toBeEnabled();
});

test("a service without a saved source offers to connect one in settings", async () => {
	const { api } = githubApi({ source: undefined });
	await renderSource(api);
	await expect.element(page.getByText("No repository is connected in this environment.")).toBeVisible();
	await page.getByRole("button", { name: "Connect a repository", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: "Connect a repository" })).toBeVisible();
});

test("Deploy latest disables while its request is in flight and deploys the new build", async () => {
	const { api } = githubApi({ builds: [githubBuild()] });
	const held = api.hold<ReturnType<typeof create<typeof CreateGitHubBuildResponseSchema>>>();
	api.on(BuildService, { createGitHubBuild: async () => await held.response });
	api.on(DeploymentService, {
		createDeployment: () => ({ deploymentId: "dep-new" }),
	});
	await renderSource(api);
	await deployLatest().click();
	await expect.element(deployLatest()).toBeDisabled();
	await deployLatest()
		.click({ force: true })
		.catch(() => undefined);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
	held.release(create(CreateGitHubBuildResponseSchema, { build: githubBuild() }));
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [request] = api.requests(DeploymentService, "createDeployment");
	expect(request).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
		regions: ["us-ca-1"],
	});
	const spec = request?.spec?.spec;
	expect(spec?.case === "service" && spec.value.build).toMatchObject({
		type: "dockerfile",
		buildId: "build-1",
	});
	await expect.element(deployLatest()).toBeEnabled();
});

test("a deployment that fails after the build keeps the build and retries only the deployment", async () => {
	const { api } = githubApi();
	let attempts = 0;
	api.on(BuildService, {
		createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
	});
	api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("the cluster is full", Code.ResourceExhausted);
			return { deploymentId: "dep-new" };
		},
	});
	await renderSource(api);
	await deployLatest().click();
	const notice = page.getByRole("alert");
	await expect.element(notice).toMatchTextContent(`Build ${COMMIT.slice(0, 7)} started, but its deployment failed`);
	await expect.element(notice).toMatchTextContent("The cluster is full.");
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	expect(api.requests(GitHubService, "deleteSource")).toHaveLength(0);
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(1);
	const [first, retry] = api.requests(DeploymentService, "createDeployment");
	expect(first?.idempotencyKey).not.toBe("");
	expect(retry?.idempotencyKey).toBe(first?.idempotencyKey);
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
});

test("Deploy latest says the service is already on the latest commit and creates nothing", async () => {
	const info = vi.spyOn(toast, "info");
	onTestFinished(() => {
		info.mockRestore();
	});
	const { api } = githubApi({ builds: [githubBuild()] });
	api.on(BuildService, {
		createGitHubBuild: () => {
			throw new ConnectError("the service already runs the latest commit of the branch", Code.AlreadyExists);
		},
	});
	await renderSource(api);
	await deployLatest().click();
	await expect.poll(() => info).toHaveBeenCalledWith("Already on the latest commit");
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
	await expect.element(deployLatest()).toBeEnabled();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a build that cannot start says why and offers Deploy latest again", async () => {
	const { api } = githubApi();
	api.on(BuildService, {
		createGitHubBuild: () => {
			throw new ConnectError("the branch no longer exists", Code.NotFound);
		},
	});
	await renderSource(api);
	await deployLatest().click();
	await expect
		.element(page.getByRole("alert"))
		.toMatchTextContent("Couldn't start the build: The branch no longer exists.");
	await expect.element(deployLatest()).toBeEnabled();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("the source form needs a valid folder and Dockerfile path and explains the builder", async () => {
	const { api } = githubApi();
	await renderSource(api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await expect
		.element(dialog)
		.toMatchTextContent(
			"Without a Dockerfile path, Loco uses a Dockerfile in the root of the folder if there is one, otherwise Railpack.",
		);
	await dialog.getByLabelText("Folder").fill("../outside");
	await dialog.getByLabelText("Dockerfile path").fill("/abs/Dockerfile");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(dialog).toMatchTextContent("The folder can't contain empty, . or .. parts");
	await expect.element(dialog).toMatchTextContent("The Dockerfile path must be relative to the repository");
	expect(api.requests(GitHubService, "setSource")).toHaveLength(0);
});

test("the edit dialog reopens from the address with unsaved changes after a page load", async () => {
	await renderSource(githubApi().api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await expect.poll(() => location.search).toContain("source=edit");
	const address = location.pathname + location.search;
	await cleanup();
	await renderSource(githubApi().api, { route: address });
	await expect.element(dialog.getByLabelText("Folder")).toHaveValue("apps/web");
});

test("unsaved changes are dropped when the source changed during the round-trip", async () => {
	await renderSource(githubApi().api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await expect.poll(() => location.search).toContain("source=edit");
	const address = location.pathname + location.search;
	await cleanup();
	const changed = githubApi();
	changed.state.revision = 4n;
	await renderSource(changed.api, { route: address });
	await expect.element(dialog.getByLabelText("Folder")).toHaveValue(".");
});

test("edits after a revision conflict are the ones a page load brings back", async () => {
	const { api, state } = githubApi();
	api.on(GitHubService, {
		setSource: () => {
			state.revision = 4n;
			throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
		},
	});
	await renderSource(api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(dialog).toMatchTextContent("This service's source changed after you opened it.");
	await dialog.getByLabelText("Dockerfile path").fill("ci/Dockerfile");
	const address = location.pathname + location.search;
	await cleanup();
	const reloaded = githubApi();
	reloaded.state.revision = 4n;
	await renderSource(reloaded.api, { route: address });
	await expect.element(dialog.getByLabelText("Folder")).toHaveValue("apps/web");
	await expect.element(dialog.getByLabelText("Dockerfile path")).toHaveValue("ci/Dockerfile");
});

test("the address opens the source dialog only for someone who may change the source", async () => {
	await renderSource(githubApi().api, { canWrite: false, route: "/?source=edit" });
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("dialog", { name: "Edit the source" })).not.toBeInTheDocument();
	await cleanup();
	await renderSource(githubApi().api, { managed: true, route: "/?source=edit" });
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("dialog", { name: "Edit the source" })).not.toBeInTheDocument();
});

test("cancelling the edit dialog forgets its unsaved changes", async () => {
	await renderSource(githubApi().api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	await expect.element(dialog.getByLabelText("Folder")).toHaveValue(".");
});

test("saving sends the form with the loaded revision", async () => {
	const { api } = githubApi();
	await renderSource(api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByLabelText("Dockerfile path").fill("ci/Dockerfile");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(api.requests(GitHubService, "setSource")).toMatchObject([
		{
			resourceId: "res-1",
			environmentId: "env-1",
			revision: 3n,
			repository: "acme/web",
			branch: "main",
			folder: "apps/web",
			dockerfilePath: "ci/Dockerfile",
		},
	]);
	await expect.element(page.getByText("ci/Dockerfile", { exact: true })).toBeVisible();
});

test("a revision conflict shows a message and keeps what the user typed", async () => {
	const { api } = githubApi();
	api.on(GitHubService, {
		setSource: () => {
			throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
		},
	});
	await renderSource(api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect
		.element(dialog)
		.toMatchTextContent("This service's source changed after you opened it. Your edits are kept");
	await expect.element(dialog.getByLabelText("Folder")).toHaveValue("apps/web");
	await expect.poll(() => api.requests(GitHubService, "getSource").length).toBeGreaterThan(1);
});

test("disconnecting asks first and sends the loaded revision", async () => {
	const { api } = githubApi();
	await renderSource(api);
	await page.getByRole("button", { name: "Disconnect", exact: true }).click();
	const dialog = page.getByRole("alertdialog", {
		name: "Disconnect the repository?",
	});
	expect(api.requests(GitHubService, "deleteSource")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Disconnect", exact: true }).click();
	await expect
		.poll(() => api.requests(GitHubService, "deleteSource"))
		.toMatchObject([{ resourceId: "res-1", revision: 3n }]);
});

test("a server without the app says so when a connection starts", async () => {
	const { api } = githubApi({ source: undefined, installations: [] });
	api.on(GitHubService, {
		startInstallation: () => {
			throw unavailable();
		},
	});
	await renderSource(api);
	await page.getByRole("button", { name: "Connect a repository", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Connect a repository" });
	await dialog.getByRole("button", { name: "Connect GitHub", exact: true }).click();
	await expect.element(dialog).toMatchTextContent("Deploying from a repository isn't set up on this Loco server.");
	await expect.element(dialog.getByRole("button", { name: "Connect GitHub", exact: true })).not.toBeInTheDocument();
});

test("a read-only viewer sees the source without actions", async () => {
	const { api } = githubApi();
	await renderSource(api, { canWrite: false });
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(deployLatest()).not.toBeInTheDocument();
	await expect.element(autoDeploy()).toBeDisabled();
});

test("a Deploy latest retry builds again after its build failed and reads newer variables", async () => {
	const { api } = githubApi();
	const { state } = settingsFixture();
	const [environment] = state.resource.environments;
	environment!.run = create(RunSettingsSchema, { env: { LOG_LEVEL: "debug" } });
	let attempts = 0;
	api.on(ResourceService, { getResource: () => ({ resource: state.resource }) });
	api.on(BuildService, {
		createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
		getBuild: () => ({ build: githubBuild(BuildStatus.FAILED) }),
	});
	api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("the cluster is full", Code.ResourceExhausted);
			return { deploymentId: "dep-new" };
		},
	});
	await renderSource(api, { running: false });
	await deployLatest().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("The cluster is full.");
	environment!.run = create(RunSettingsSchema, { env: { LOG_LEVEL: "warn" } });
	await page.getByRole("button", { name: "Retry deployment", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(2);
	expect(api.requests(BuildService, "createGitHubBuild")).toHaveLength(2);
	const spec = api.requests(DeploymentService, "createDeployment")[1]?.spec?.spec;
	expect(spec?.case === "service" && spec.value.env).toEqual({ LOG_LEVEL: "warn" });
});

test("Deploy latest where nothing runs builds and deploys the stored variables and command", async () => {
	const { api } = githubApi();
	const { state } = settingsFixture();
	const [environment] = state.resource.environments;
	environment!.run = create(RunSettingsSchema, { env: { LOG_LEVEL: "debug" }, args: ["serve"] });
	api.on(ResourceService, { getResource: () => ({ resource: state.resource }) });
	api.on(BuildService, {
		createGitHubBuild: () =>
			create(CreateGitHubBuildResponseSchema, { build: githubBuild(BuildStatus.AWAITING_UPLOAD) }),
	});
	api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-new" }) });
	await renderSource(api, { running: false });
	await deployLatest().click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [request] = api.requests(DeploymentService, "createDeployment");
	// No regions: the API deploys to every enabled one.
	expect(request?.regions).toEqual([]);
	const spec = request?.spec?.spec;
	expect(spec?.case === "service" && spec.value).toMatchObject({
		build: { type: "dockerfile", buildId: "build-1" },
		env: { LOG_LEVEL: "debug" },
		args: ["serve"],
		port: 8080,
	});
});

test("a server without the app disables connecting a repository up front", async () => {
	const { api } = githubApi({
		source: undefined,
		configured: false,
		installations: [],
	});
	await renderSource(api);
	await expect.element(page.getByText("Deploying from a repository isn't set up on this Loco server.")).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Connect a repository", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText(HINT)).not.toBeInTheDocument();
});

test("a service without a source offers repository deploys in a hint on a configured server", async () => {
	const { api } = githubApi({ source: undefined });
	await renderSource(api);
	await expect.element(page.getByRole("button", { name: "Connect a repository", exact: true })).toBeVisible();
	await expect.element(page.getByText(HINT)).toBeVisible();
});

test("a non-member with no installations still sees the hint on a configured server", async () => {
	const { api } = githubApi({ source: undefined });
	api.on(TokenService, { getScopes: () => ({ scopes: [] }) });
	await renderSource(api);
	await expect.element(page.getByText(HINT)).toBeVisible();
	expect(api.requests(GitHubService, "listInstallations")).toHaveLength(0);
});

test("a service with a saved source shows no hint", async () => {
	const { api } = githubApi();
	await renderSource(api);
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(page.getByText(HINT)).not.toBeInTheDocument();
});

test("the next Save after a conflict sends the reloaded revision", async () => {
	const { api, state } = githubApi();
	let attempts = 0;
	api.on(GitHubService, {
		setSource: (request) => {
			attempts += 1;
			if (attempts === 1) {
				state.revision = 9n;
				throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
			}
			return {
				source: {
					repository: request.repository,
					branch: request.branch,
					folder: request.folder,
				},
				revision: 10n,
			};
		},
	});
	await renderSource(api);
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(dialog).toMatchTextContent("Your edits are kept");
	await expect.poll(() => api.requests(GitHubService, "getSource").length).toBeGreaterThan(1);
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => api.requests(GitHubService, "setSource")).toHaveLength(2);
	expect(api.requests(GitHubService, "setSource").map((r) => r.revision)).toEqual([3n, 9n]);
	expect(api.requests(GitHubService, "setSource")[1]?.folder).toBe("apps/web");
});

test("a saved edit forgets a build kept for a retry", async () => {
	const { api } = githubApi();
	api.on(BuildService, {
		createGitHubBuild: () => create(CreateGitHubBuildResponseSchema, { build: githubBuild() }),
	});
	api.on(DeploymentService, {
		createDeployment: () => {
			throw new ConnectError("the cluster is full", Code.ResourceExhausted);
		},
	});
	await renderSource(api);
	await deployLatest().click();
	await expect.element(page.getByRole("button", { name: "Retry deployment", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Edit the source" });
	await dialog.getByLabelText("Folder").fill("apps/web");
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.element(deployLatest()).toBeVisible();
});

test("without write access to the organization nobody is offered a connection", async () => {
	const { api } = githubApi({
		source: undefined,
		installations: [],
		orgScope: Scope.READ,
	});
	await renderSource(api);
	await page.getByRole("button", { name: "Connect a repository", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Connect a repository" });
	await expect.element(dialog).toMatchTextContent("Ask an organization admin to connect one.");
	await expect.element(dialog.getByRole("button", { name: "Connect GitHub", exact: true })).not.toBeInTheDocument();
});

test("someone outside the organization makes no request for its accounts", async () => {
	const { api } = githubApi({ orgScope: Scope.UNSPECIFIED });
	await renderSource(api);
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Edit", exact: true }).click();
	await expect
		.element(page.getByRole("dialog", { name: "Edit the source" }))
		.toMatchTextContent("Only members of the organization can build from a repository.");
	expect(api.requests(GitHubService, "listInstallations")).toHaveLength(0);
});

test("a source that loco.yaml manages is read-only and keeps Deploy latest", async () => {
	const { api } = githubApi({ builds: [githubBuild()] });
	await renderSource(api, { managed: true });
	await expect.element(page.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(deployLatest()).toBeVisible();
	await expect.element(autoDeploy()).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Edit", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Disconnect", exact: true })).not.toBeInTheDocument();
});

test("a managed service without a saved source offers no connect button and loads no installations", async () => {
	const { api } = githubApi({ source: undefined });
	await renderSource(api, { managed: true });
	await expect.element(page.getByText("No repository is connected in this environment.")).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Connect a repository" })).not.toBeInTheDocument();
	expect(api.requests(GitHubService, "listInstallations")).toHaveLength(0);
});

test("a service built from a repository has no image to edit, and saving keeps its build", async () => {
	const fixture = settingsFixture();
	const spec = fixture.state.deployments[0]!.spec!.spec;
	if (spec.case !== "service") throw new Error("Expected service");
	spec.value.build!.type = "dockerfile";
	spec.value.build!.buildId = "build-1";
	fixture.api
		.on(GitHubService, { getSource: () => ({ source: SAVED, revision: 1n }), listInstallations: () => ({}) })
		.on(BuildService, { listBuilds: () => ({}) });
	await renderResource(fixture, { group: "env" });
	const sampling = page.getByRole("textbox", { name: "Trace sampling", exact: true });
	await sampling.fill("25");
	await openGroup("Source");
	await expect.element(page.getByRole("button", { name: "Disconnect", exact: true })).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Tag or digest", exact: true })).not.toBeInTheDocument();
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{ spec: { spec: { case: "service", value: { build: { type: "dockerfile", buildId: "build-1" } } } } },
	]);
});

test("an image typed before a repository was connected is not an unsaved change", async () => {
	const fixture = settingsFixture();
	const state: { source?: typeof SAVED } = {};
	fixture.api
		.on(GitHubService, {
			getSource: () => ({ ...state, revision: 1n }),
			listInstallations: () => ({ configured: true }),
		})
		.on(BuildService, { listBuilds: () => ({}) });
	const { queryClient } = await renderResource(fixture);
	const leaving = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
	await page.getByRole("textbox", { name: "Tag or digest", exact: true }).fill("3");
	await expect.poll(leaving).toBe(true);
	state.source = SAVED;
	await queryClient.invalidateQueries();
	await expect.element(page.getByText("Your image change won't be saved", { exact: false })).toBeVisible();
	await expect.poll(leaving).toBe(false);
});
