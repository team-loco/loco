import { clone, create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { useState } from "react";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentService, JobDeploymentSpecSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import {
	EnvironmentStatusSchema,
	JobSpecSchema,
	RegionAvailability,
	ResourceSchema,
	ResourceSpecSchema,
	ResourceService,
	RunSettingsSchema,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { AuthProvider } from "@/auth/AuthProvider";
import { Toaster } from "@/components/design/Sonner";
import { ContextProvider } from "@/context/ContextProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { JobSettingsView } from "@/pages/job/JobSettings";
import { FakeApi, renderApp } from "../fixture";
import { githubBuild } from "../github/github-fixture";

const WEST = "us-ca-1";
const EAST = "us-va-1";
const IMAGE = "registry.example.com/report:1";
const DIGEST = `sha256:${"a".repeat(64)}`;

interface JobFixture {
	timeZone?: string;
	regions?: string[];
	disabled?: string[];
	schedule?: string;
	/** Stores no time limit, as a job created without one does. */
	noTimeLimit?: boolean;
	/** The stored run settings. */
	run?: { args?: string[]; env?: Record<string, string>; volume?: { volumeId: string; path: string } };
}

function jobResource(job: JobFixture): Resource {
	const target = (enabled: boolean) => ({ enabled, cpu: "100m", memory: "128Mi" });
	return create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "report",
		name: "Report",
		environments: [
			{
				environmentId: "env-1",
				revision: 1n,
				runRevision: 1n,
				run: job.run ?? {},
				spec: {
					spec: {
						case: "job",
						value: create(JobSpecSchema, {
							schedule: job.schedule ?? "0 9 * * *",
							timeZone: job.timeZone ?? "",
							paused: true,
							retries: 0,
							...(job.noTimeLimit === true ? {} : { timeoutSeconds: 3600 }),
							regions: {
								...Object.fromEntries((job.regions ?? [WEST]).map((region) => [region, target(true)])),
								...Object.fromEntries((job.disabled ?? []).map((region) => [region, target(false)])),
							},
						}),
					},
				},
			},
		],
	});
}

/**
 * A job's settings with fakes of the two calls a save makes. `state.stored` is the resource the API holds:
 * an update is refused when its revision is not the stored one, and a deployment is refused for a region
 * the stored job does not enable.
 */
async function renderJobSettings(
	initial: Resource,
	{
		regionsFail = null,
		repository,
		sourceFails = false,
		deployed = true,
		live,
		settingsSavePlaces = false,
	}: {
		regionsFail?: Code | null;
		repository?: string;
		sourceFails?: boolean;
		deployed?: boolean;
		/** The live deployment of each region that runs one; every configured region of a deployed job by default. */
		live?: Record<string, string>;
		/** The settings save places the job in its regions. */
		settingsSavePlaces?: boolean;
	} = {},
) {
	const configured = initial.environments[0]?.spec?.spec;
	if (configured?.case !== "job") throw new Error("not a job");
	const running =
		live ??
		(deployed ? Object.fromEntries(Object.keys(configured.value.regions).map((region) => [region, "dep-1"])) : {});
	const resource = clone(ResourceSchema, initial);
	resource.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: "env-1",
			regions: Object.entries(running).map(([region, deploymentId]) => ({ region, deploymentId })),
		}),
	];
	const state = { stored: clone(ResourceSchema, resource), deployFails: false, runRefused: false, regionsFail };
	let connected = repository;
	const storedConfig = () => {
		const config = state.stored.environments[0];
		if (config === undefined) throw new Error("no environment");
		return config;
	};
	const api = new FakeApi()
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "Acme" }] }) })
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "Shared", slug: "shared" } }),
		})
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "Production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				jobDefaults: { timeoutSeconds: 1800, maxRetries: 5, maxTimeoutSeconds: 86400 },
				sizeLimits: {
					minReplicas: 1,
					maxReplicas: 10,
					minCpuMillis: 100,
					maxCpuMillis: 4000,
					minMemoryBytes: 134217728n,
					maxMemoryBytes: 8589934592n,
				},
			}),
		})
		.on(GitHubService, {
			listInstallations: () => ({ installations: [{ id: 7n, accountLogin: "acme" }], configured: true }),
			listRepositories: () => ({
				repositories: [{ fullName: "acme/web", defaultBranch: "main", installationId: 7n }],
			}),
			listBranches: () => ({ branches: ["main"] }),
			getSource: () => {
				if (sourceFails) throw new ConnectError("source store unavailable", Code.Unavailable);
				return connected === undefined
					? { revision: 1n }
					: { source: { repository: connected, branch: "main", folder: ".", autoDeploy: true }, revision: 1n };
			},
			setSource: (request) => {
				connected = request.repository;
				return { revision: 2n };
			},
		})
		.on(BuildService, { listBuilds: () => ({}), getBuild: () => ({ build: githubBuild() }) })
		.on(ResourceService, {
			listRegions: () => {
				if (state.regionsFail !== null) throw new ConnectError("region health unavailable", state.regionsFail);
				return {
					regions: [WEST, EAST].map((region) => ({
						region,
						healthStatus: "healthy",
						availability: RegionAvailability.AVAILABLE,
					})),
				};
			},
			getResource: () => ({ resource: state.stored }),
			getResourceEnv: () => ({ env: storedConfig().run?.env ?? {} }),
			listWorkspaceResources: () => ({ resources: [state.stored] }),
			updateResource: (request) => {
				const config = storedConfig();
				if (request.run !== undefined) {
					if (state.runRefused) throw new ConnectError("unknown secret TOKEN", Code.InvalidArgument);
					if (request.runRevision !== config.runRevision)
						throw new ConnectError("the run settings changed since they were loaded", Code.FailedPrecondition);
					config.run = clone(RunSettingsSchema, request.run);
					config.runRevision += 1n;
					return {};
				}
				if (request.revision !== config.revision)
					throw new ConnectError("the resource changed since it was loaded", Code.FailedPrecondition);
				if (request.job !== undefined) {
					config.spec = create(ResourceSpecSchema, { spec: { case: "job", value: request.job } });
					config.revision += 1n;
					if (settingsSavePlaces) {
						state.stored.environmentStatuses = [
							create(EnvironmentStatusSchema, {
								environmentId: "env-1",
								regions: Object.keys(request.job.regions).map((region) => ({ region, deploymentId: "dep-3" })),
							}),
						];
					}
				}
				return {};
			},
		})
		.on(DeploymentService, {
			resolveImage: ({ image }) => ({ image: `${image}@${DIGEST}` }),
			createDeployment: (request) => {
				if (state.deployFails) throw new ConnectError("no cluster accepts the deployment", Code.Unavailable);
				const stored = storedConfig().spec?.spec;
				const regions = stored?.case === "job" ? stored.value.regions : {};
				for (const region of request.regions) {
					if (regions[region]?.enabled !== true)
						throw new ConnectError(`region not enabled: ${region}`, Code.InvalidArgument);
				}
				return { deploymentId: "dep-2" };
			},
		});
	const version = create(JobDeploymentSpecSchema, {
		build:
			repository === undefined
				? { type: "image", image: `${IMAGE}@${DIGEST}` }
				: { type: "dockerfile", buildId: "build-1" },
		regions: Object.fromEntries(
			Object.keys(configured.value.regions).map((region) => [region, { cpu: "100m", memory: "128Mi" }]),
		),
		timeoutSeconds: 1800,
	});
	let takeOver = () => {};
	function Page() {
		const [loaded, setLoaded] = useState(resource);
		takeOver = () => {
			const managed = clone(ResourceSchema, resource);
			managed.partial = "app";
			setLoaded(managed);
		};
		const stored = loaded.environments[0]?.spec?.spec;
		if (stored?.case !== "job") throw new Error("not a job");
		return (
			<JobSettingsView
				resource={loaded}
				environmentId="env-1"
				config={stored.value}
				version={deployed ? version : undefined}
				image={deployed ? IMAGE : ""}
				build={deployed ? version.build : undefined}
				canWrite
				canDelete
				onDelete={() => undefined}
				onSaved={async () => {
					setLoaded(clone(ResourceSchema, state.stored));
					await Promise.resolve();
				}}
				nextMs={[]}
				nowMs={Date.now()}
			/>
		);
	}
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<ContextProvider>
					<Page />
				</ContextProvider>
			</ThemeProvider>
		</AuthProvider>,
		{
			api,
			route: "/org/org-1/wks/ws-1/resource/res-1?env=production",
			path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		},
	);
	return {
		api,
		state,
		takeOver: () => {
			takeOver();
		},
	};
}

const toggle = (region: string) =>
	page.getByRole("region", { name: "Regions", exact: true }).getByRole("button", { name: new RegExp(region) });
const tag = () => page.getByRole("textbox", { name: "Tag or digest", exact: true });
const zone = () => page.getByRole("combobox", { name: "Time zone" });
const save = () => page.getByRole("button", { name: "Save", exact: true });
const command = () => page.getByRole("textbox", { name: "Start command", exact: true });

async function saveAndSettle(api: FakeApi) {
	await expect.element(save()).toBeEnabled();
	// A toast left by an earlier test can cover the button, so click the element itself.
	(save().element() as HTMLElement).click();
	await expect
		.poll(
			() =>
				api.requests(ResourceService, "updateResource").length +
				api.requests(DeploymentService, "createDeployment").length,
		)
		.toBeGreaterThan(0);
}

const deployedJob = (api: FakeApi, index = 0) => {
	const spec = api.requests(DeploymentService, "createDeployment")[index]?.spec?.spec;
	if (spec?.case !== "job") throw new Error("not a job deployment");
	return spec.value;
};

test("an unset time limit shows empty and stays unset when another setting is saved", async () => {
	const { api } = await renderJobSettings(jobResource({ noTimeLimit: true }));
	const limit = page.getByRole("textbox", { name: "Time limit (seconds)", exact: true });
	await expect.element(limit).toHaveValue("");
	await expect.element(limit).not.toHaveAttribute("aria-invalid", "true");
	await expect.element(page.getByText("Empty uses the default of 1800 seconds.", { exact: false })).toBeVisible();
	await zone().fill("Europe/Berlin");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(update?.job?.timeZone).toBe("Europe/Berlin");
	expect(update?.job?.timeoutSeconds).toBeUndefined();
});

test("clearing a set time limit saves the job without one", async () => {
	const { api } = await renderJobSettings(jobResource({}));
	const limit = page.getByRole("textbox", { name: "Time limit (seconds)", exact: true });
	await expect.element(limit).toHaveValue("3600");
	await limit.fill("");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(update?.job?.schedule).toBe("0 9 * * *");
	expect(update?.job?.timeoutSeconds).toBeUndefined();
});

test("clearing the time zone saves the job in UTC and the deployment sends no zone", async () => {
	const { api, state } = await renderJobSettings(jobResource({ timeZone: "Europe/Berlin" }));
	await expect.element(zone()).toHaveValue("Europe/Berlin");
	await zone().fill("");
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(update?.job?.timeZone).toBe("UTC");
	const spec = deployedJob(api);
	expect(spec.timeZone).toBe("");
	expect(spec.schedule).toBeUndefined();
	expect(spec.retries).toBeUndefined();
	expect(spec.timeoutSeconds).toBeUndefined();
	expect(spec.regions).toEqual({});
	const stored = state.stored.environments[0]?.spec?.spec;
	expect(stored?.case === "job" ? stored.value.timeZone : undefined).toBe("UTC");
});

test("adding a region and changing the image in one save succeeds", async () => {
	const { api } = await renderJobSettings(jobResource({}));
	await toggle(EAST).click();
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(Object.keys(update?.job?.regions ?? {}).toSorted()).toEqual([WEST, EAST]);
	expect(api.requests(DeploymentService, "createDeployment")[0]?.regions.toSorted()).toEqual([WEST, EAST]);
});

test("enabling a disabled region and changing the image in one save succeeds", async () => {
	const { api } = await renderJobSettings(jobResource({ disabled: [EAST] }));
	await toggle(EAST).click();
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(update?.job?.regions[EAST]?.enabled).toBe(true);
	expect(api.requests(DeploymentService, "createDeployment")[0]?.regions.toSorted()).toEqual([WEST, EAST]);
});

test("a change a teammate saved after the page loaded is a conflict, not an overwrite", async () => {
	const { api, state } = await renderJobSettings(jobResource({}));
	const teammate = state.stored.environments[0];
	if (teammate === undefined) throw new Error("no environment");
	teammate.revision = 2n;
	await toggle(EAST).click();
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.element(page.getByText(/resource changed since it was loaded/i)).toBeVisible();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	const stored = teammate.spec?.spec;
	expect(stored?.case === "job" ? Object.keys(stored.value.regions) : []).toEqual([WEST]);
});

test("an image change alone sends no settings update", async () => {
	const { api } = await renderJobSettings(jobResource({}));
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(0);
	expect(deployedJob(api).timeZone).toBe("");
});

test("a failed deployment after the settings saved says so", async () => {
	const { api, state } = await renderJobSettings(jobResource({ timeZone: "Europe/Berlin" }));
	state.deployFails = true;
	await zone().fill("");
	await tag().fill("2");
	await saveAndSettle(api);
	await expect
		.element(page.getByText("The settings saved, but the new version did not deploy.", { exact: false }))
		.toBeVisible();
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(1);
});

test("a failed region listing is reported and Retry restores the region health", async () => {
	const { state } = await renderJobSettings(jobResource({}), { regionsFail: Code.Unavailable });
	await expect.element(page.getByText("Couldn’t load the regions")).toBeVisible();
	await expect.element(toggle(WEST)).toBeVisible();
	await expect.element(page.getByText("No cluster in this region")).not.toBeInTheDocument();
	state.regionsFail = null;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(page.getByText("Couldn’t load the regions")).not.toBeInTheDocument();
});

test("a region listing the user may not read shows no error and the job's own regions stay editable", async () => {
	await renderJobSettings(jobResource({}), { regionsFail: Code.PermissionDenied });
	await expect.element(toggle(WEST)).toBeVisible();
	await expect.element(page.getByText("Couldn’t load the regions")).not.toBeInTheDocument();
	await expect.element(page.getByText("No cluster in this region")).not.toBeInTheDocument();
});

test("a repository job shows its source in place of the image, and a save keeps its build", async () => {
	const { api } = await renderJobSettings(jobResource({}), { repository: "acme/web" });
	const source = page.getByRole("region", { name: "Source", exact: true });
	await expect.element(source.getByText("acme/web", { exact: true })).toBeVisible();
	await expect.element(source.getByText("from the latest deployed build", { exact: false })).toBeVisible();
	await expect.element(tag()).not.toBeInTheDocument();
	await expect.element(page.getByRole("textbox", { name: "Repository", exact: true })).not.toBeInTheDocument();
	await page.getByRole("textbox", { name: "Start command", exact: true }).fill("./report");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(deployedJob(api).build).toMatchObject({ type: "dockerfile", buildId: "build-1" });
	expect(api.requests(DeploymentService, "createDeployment")[0]?.baseDeploymentId).toBe("dep-1");
	expect(runSaves(api)).toHaveLength(0);
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
	expect(api.requests(GitHubService, "deleteSource")).toHaveLength(0);
});

test("an image job can connect a repository from its settings", async () => {
	await renderJobSettings(jobResource({}));
	await expect.element(tag()).toHaveValue("1");
	await expect.element(page.getByRole("button", { name: "Connect a repository", exact: true })).toBeVisible();
});

test("a job whose source cannot be read shows why, offers no image and keeps its build on save", async () => {
	const { api } = await renderJobSettings(jobResource({}), { sourceFails: true });
	const source = page.getByRole("region", { name: "Source", exact: true });
	await expect.element(source.getByText("Couldn’t load the source", { exact: true })).toBeVisible();
	await expect.element(tag()).not.toBeInTheDocument();
	await page.getByRole("group", { name: "Command", exact: true }).getByRole("button", { name: "Add" }).click();
	await page.getByRole("textbox", { name: "Command 1", exact: true }).fill("./report");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(DeploymentService, "resolveImage")).toHaveLength(0);
});

test("a repository job that never deployed stores a command change and sends no deployment", async () => {
	const { api } = await renderJobSettings(jobResource({}), { repository: "acme/web", deployed: false });
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.element(page.getByText("No redeploy needed.")).toBeVisible();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("connecting a repository to an image job says what still runs and that a typed image is not saved", async () => {
	await renderJobSettings(jobResource({}));
	await tag().fill("2");
	await page.getByRole("button", { name: "Connect a repository", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Connect a repository" });
	await dialog.getByRole("button", { name: "Repository", exact: true }).click();
	await page.getByRole("option", { name: /acme\/web/ }).click();
	await dialog.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(tag()).not.toBeInTheDocument();
	const source = page.getByRole("region", { name: "Source", exact: true });
	await expect.element(source.getByText("Your image change won't be saved", { exact: false })).toBeVisible();
	await expect.element(source.getByText("Runs still use the image", { exact: false })).toBeVisible();
});

const STORED = { args: ["./stored"], env: { MODE: "stored" } };

/** A repository job whose first build failed: a version exists and no region runs it. */
const renderFailedFirstBuild = async () =>
	await renderJobSettings(jobResource({ run: STORED }), { repository: "acme/web", live: {} });

const runSaves = (api: FakeApi) =>
	api.requests(ResourceService, "updateResource").filter((request) => request.run !== undefined);

test("where nothing runs, a command change is stored and no deployment starts", async () => {
	const { api } = await renderFailedFirstBuild();
	await expect.element(command()).toHaveValue("./stored");
	await expect.element(page.getByRole("textbox", { name: "Variable name", exact: true })).toHaveValue("MODE");
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.element(page.getByText("No redeploy needed.")).toBeVisible();
	await expect.element(page.getByText("Saved Report")).toBeVisible();
	const [saved] = runSaves(api);
	expect(saved?.runRevision).toBe(1n);
	expect(saved?.run?.args).toEqual(["./report"]);
	expect(saved?.run?.env).toEqual({ MODE: "stored" });
	expect(saved?.run?.build).toBeUndefined();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await expect.element(command()).toHaveValue("./report");
	await expect.element(save()).not.toBeInTheDocument();
});

test("where nothing runs, saving a command keeps the job's volume", async () => {
	const volume = { volumeId: "vol-1", path: "/data" };
	const { api } = await renderJobSettings(jobResource({ run: { ...STORED, volume } }), {
		repository: "acme/web",
		live: {},
	});
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.poll(() => runSaves(api)).toHaveLength(1);
	expect(runSaves(api)[0]?.run?.volume).toMatchObject(volume);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("where nothing runs, a schedule change saves before the command and no deployment starts", async () => {
	const { api } = await renderFailedFirstBuild();
	await zone().fill("Europe/Berlin");
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.element(page.getByText("No redeploy needed.")).toBeVisible();
	const saves = api.requests(ResourceService, "updateResource");
	expect(saves.map((request) => [request.job !== undefined, request.run !== undefined])).toEqual([
		[true, false],
		[false, true],
	]);
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a settings save that places the job does not say nothing redeploys", async () => {
	const { api } = await renderJobSettings(jobResource({ run: STORED }), {
		repository: "acme/web",
		live: {},
		settingsSavePlaces: true,
	});
	await zone().fill("Europe/Berlin");
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.element(page.getByText("Saved", { exact: true })).toBeVisible();
	expect(runSaves(api)).toHaveLength(1);
	await expect.element(page.getByText("No redeploy needed.")).not.toBeInTheDocument();
});

test("where nothing runs, a stale run revision saves nothing and says the job changed", async () => {
	const { api, state } = await renderFailedFirstBuild();
	const teammate = state.stored.environments[0];
	if (teammate === undefined) throw new Error("no environment");
	teammate.runRevision = 2n;
	teammate.run = create(RunSettingsSchema, { args: ["./theirs"], env: { MODE: "theirs" } });
	await command().fill("./report");
	await expect.element(save()).toBeEnabled();
	(save().element() as HTMLElement).click();
	await expect.element(page.getByText("changed while you were saving", { exact: false })).toBeVisible();
	expect(api.requests(ResourceService, "updateResource")).toHaveLength(0);
	await expect.element(page.getByRole("textbox", { name: "Value of MODE", exact: true })).toHaveValue("theirs");
});

test("a refused command after saved settings says which saved and keeps the edit", async () => {
	const { api, state } = await renderFailedFirstBuild();
	state.runRefused = true;
	await zone().fill("Europe/Berlin");
	await command().fill("./report");
	await saveAndSettle(api);
	await expect
		.element(
			page.getByText("The settings saved, but the start command did not. unknown secret TOKEN", { exact: false }),
		)
		.toBeVisible();
	await expect.element(command()).toHaveValue("./report");
	await expect.element(zone()).toHaveValue("Europe/Berlin");
	await expect.element(save()).toBeEnabled();
});

test("where nothing runs, an edited image still deploys", async () => {
	const { api } = await renderJobSettings(jobResource({ run: STORED }), { live: {} });
	await tag().fill("2");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(deployedJob(api).args).toEqual(["./stored"]);
	expect(runSaves(api)).toHaveLength(0);
});

test("a job whose regions run different deployments still deploys", async () => {
	const { api } = await renderJobSettings(jobResource({ regions: [WEST, EAST] }), {
		repository: "acme/web",
		live: { [WEST]: "dep-1", [EAST]: "dep-0" },
	});
	await command().fill("./report");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(api.requests(DeploymentService, "createDeployment")[0]?.baseDeploymentId).toBe("");
	expect(runSaves(api)).toHaveLength(0);
});

test("a job managed by loco.yaml is read-only apart from its name", async () => {
	const resource = jobResource({ run: { volume: { volumeId: "vol-1", path: "/data" } } });
	resource.partial = "app";
	await renderJobSettings(resource);
	await expect
		.element(page.getByRole("note").filter({ hasText: "Managed by loco.yaml. Change settings" }))
		.toBeVisible();
	await expect.element(zone()).toBeDisabled();
	await expect.element(toggle(EAST)).toBeDisabled();
	await expect.element(tag()).toBeDisabled();
	await expect.element(page.getByRole("button", { name: "Paste .env" })).toBeDisabled();
	const startCommand = page.getByRole("region", { name: "Start command", exact: true });
	await expect.element(startCommand.getByRole("button", { name: "Add" }).first()).toBeDisabled();
	await expect.element(page.getByRole("textbox", { name: "Retries", exact: true })).toBeDisabled();
	await expect.element(page.getByRole("textbox", { name: "Description" })).toBeDisabled();
	const general = page.getByRole("region", { name: "General", exact: true });
	await expect.element(general.getByRole("textbox", { name: "Name", exact: true })).toBeEnabled();
	await expect.element(page.getByText("Deleting here causes drift with loco.yaml.")).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Folder", exact: true })).toHaveValue("/data");
	await expect.element(page.getByRole("textbox", { name: "Folder", exact: true })).toBeDisabled();
	await expect.element(page.getByText("Change its volume in the file.", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Detach volume" })).not.toBeInTheDocument();
});

test("edits left unsaved when loco.yaml takes a job over are not saved", async () => {
	const { api, takeOver } = await renderJobSettings(jobResource({}));
	await tag().fill("2");
	await zone().fill("Europe/Berlin");
	await expect.element(save()).toBeVisible();
	takeOver();
	await expect.element(save()).not.toBeInTheDocument();
	await expect.element(tag()).toHaveValue("1");
	await page.getByRole("textbox", { name: "Name", exact: true }).fill("Nightly");
	await saveAndSettle(api);
	await expect.poll(() => api.requests(ResourceService, "updateResource")).toHaveLength(1);
	const [update] = api.requests(ResourceService, "updateResource");
	expect(update?.name).toBe("Nightly");
	expect(update?.job).toBeUndefined();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a managed job where nothing runs shows its stored command and variables, disabled", async () => {
	const resource = jobResource({ run: STORED });
	resource.partial = "app";
	await renderJobSettings(resource, { repository: "acme/web", live: {} });
	await expect.element(command()).toHaveValue("./stored");
	await expect.element(command()).toBeDisabled();
	const value = page.getByRole("textbox", { name: "Value of MODE", exact: true });
	await expect.element(value).toHaveValue("stored");
	await expect.element(value).toBeDisabled();
});
