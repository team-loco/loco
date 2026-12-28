import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { JobMissedReason, JobRunOutcome, JobRunTrigger } from "@gen/loco/deployment/v1/job_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { EnvironmentSchema, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import {
	EnvironmentStatusSchema,
	ResourceSchema,
	ResourceService,
	ResourceType,
	ResourceStatus,
	RegionAvailability,
} from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { toast } from "sonner";
import { afterEach, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Resource } from "@/pages/Resource";
import type { JobDraft } from "@/lib/drafts";
import { githubBuild } from "../github/github-fixture";
import { FakeApi, renderConsole } from "../fixture";
import {
	base as draftBase,
	config as serviceConfig,
	EAST,
	key,
	PINNED,
	REGION,
	renderService,
	serviceFixture,
	WORKSPACE,
} from "../scaling/service-fixture";

// A toast outlives its test and covers the footer of the next draft panel.
afterEach(() => {
	toast.dismiss();
});

const env = create(EnvironmentSchema, { id: "env-1", workspaceId: "ws-1", name: "Production", slug: "production" });
const base = "/org/org-1/wks/ws-1";
const regions = ["us-ca-1", "us-va-1"] as const;
const blocker = "run-previous-12345678";
const resource = create(ResourceSchema, {
	id: "res-1",
	workspaceId: "ws-1",
	name: "nightly-backup",
	slug: "nightly-backup",
	type: ResourceType.JOB,
	environments: [
		{
			environmentId: env.id,
			spec: {
				spec: {
					case: "job",
					value: {
						schedule: "0 3 * * *",
						timeZone: "UTC",
						regions: { "us-ca-1": { enabled: true, cpu: "100m", memory: "128Mi" } },
						timeoutSeconds: 300,
					},
				},
			},
		},
	],
	environmentStatuses: [
		{
			environmentId: env.id,
			regions: [
				{
					region: "us-ca-1",
					deploymentId: "dep-job",
					placedDeploymentId: "dep-job",
					placementStatus: PlacementStatus.RUNNING,
				},
			],
		},
	],
});
const deployment = create(DeploymentSchema, {
	id: "dep-job",
	resourceId: resource.id,
	environmentId: env.id,
	status: DeploymentStatus.RUNNING,
	createdAt: timestampFromMs(Date.now() - 3600000),
	startedAt: timestampFromMs(Date.now() - 3600000),
	placements: [{ region: regions[0], live: true, status: PlacementStatus.RUNNING }],
	spec: {
		spec: {
			case: "job",
			value: {
				build: { type: "image", image: "example.invalid/backup:1" },
				schedule: "0 3 * * *",
				timeZone: "UTC",
				timeoutSeconds: 300,
				regions: { "us-ca-1": { cpu: "100m", memory: "128Mi" } },
			},
		},
	},
});

function jobApi() {
	return new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(ConfigService, {
			getConfig: () => ({
				defaultRegion: regions[0],
				jobDefaults: {
					cpu: "100m",
					memory: "128Mi",
					timeoutSeconds: 300,
					retries: 0,
					maxTimeoutSeconds: 3600,
					maxRetries: 10,
				},
				sizeLimits: { minCpuMillis: 100, maxCpuMillis: 4000, minMemoryBytes: 134217728n, maxMemoryBytes: 8589934592n },
				historyRetention: { events: { seconds: 604800n } },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [resource] }),
			listRegions: () => ({
				regions: regions.map((region) => ({ region, availability: RegionAvailability.AVAILABLE })),
			}),
			getResource: () => ({ resource }),
			getResourceEnv: () => ({}),
			listResourceOutputs: () => ({}),
			queryJobActivity: () => ({}),
			listJobRuns: () => ({
				runs: [
					{
						id: "run-missed",
						region: "us-ca-1",
						trigger: JobRunTrigger.SCHEDULE,
						scheduledAt: timestampFromMs(Date.now()),
						outcome: JobRunOutcome.MISSED,
						missedReason: JobMissedReason.STILL_RUNNING,
						blockedByRunId: blocker,
					},
				],
			}),
			triggerJobRun: () => ({}),
			setJobPaused: () => ({}),
		})
		.on(DeploymentService, {
			resolveImage: (request) => ({ image: request.image }),
			listDeployments: () => ({ deployments: [deployment] }),
			getDeployment: () => ({ deployment }),
			queryDeploymentBuckets: () => ({}),
		})
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Owner" } }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }), listOrgMembers: () => ({}) })
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: { id: "ws-1", orgId: "org-1", name: "shared", effectiveRetention: { logDays: 7, metricDays: 7 } },
			}),
			listOrgWorkspaces: () => ({ workspaces: [{ id: "ws-1", orgId: "org-1", name: "shared" }] }),
		})
		.on(EnvironmentService, { listEnvironments: () => ({ environments: [env] }) })
		.on(EventService, { listEvents: () => ({}), async *streamEvents() {} })
		.on(SecretService, { listSecrets: () => ({}) })
		.on(ObservabilityService, { queryMetrics: () => ({}) });
}
const field = (name: string) => page.getByRole("textbox", { name, exact: true });
/** Holds every lookup of a resource by slug, the check of whether a name is taken, until released. */
function holdNameLookups(api: FakeApi) {
	const held = api.hold<{ resource: undefined }>();
	api.on(ResourceService, {
		getResource: async (request) => {
			if (request.key.case === "slugKey") return await held.response;
			return { resource };
		},
	});
	return held;
}

/** Waits until the form has asked whether `slug` is taken. */
async function lookedUp(api: FakeApi, slug: string) {
	await expect
		.poll(() =>
			api
				.requests(ResourceService, "getResource")
				.some((request) => request.key.case === "slugKey" && request.key.value.slug === slug),
		)
		.toBe(true);
}

test("job settings wait for workspace names before allowing a rename", async () => {
	const api = jobApi();
	const held = holdNameLookups(api);
	await renderConsole(<Resource />, {
		api,
		route: `${base}/resource/res-1?env=production&tab=settings`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
	});
	await expect.element(page.getByRole("navigation", { name: "Settings sections", exact: true })).toBeVisible();
	await field("Name").fill("renamed-backup");
	await lookedUp(api, "renamed-backup");
	const save = page.getByRole("button", { name: "Save", exact: true });
	await expect.element(save).toBeDisabled();
	const wrapper = save.element().parentElement;
	if (wrapper === null) throw new Error("Save has no wrapper");
	await page.elementLocator(wrapper).hover();
	await expect.element(page.getByText("Resource names must load before saving.", { exact: true })).toBeVisible();
	held.release({ resource: undefined });
	await expect.element(save).toBeEnabled();
});

test("a missed run names its blocker and Run now and Pause send the selected job and environment", async () => {
	const api = jobApi();
	await renderConsole(<Resource />, {
		api,
		route: `${base}/resource/res-1?env=production`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
	});
	await expect
		.element(page.getByRole("row").filter({ hasText: "Missed" }))
		.toMatchTextContent(`Run ${blocker.slice(-8)} was still going`);
	const tabs = page.getByRole("tablist", { name: "History", exact: true }).getByRole("tab");
	await expect
		.poll(() => tabs.elements().map((element) => element.textContent))
		.toEqual(["Runs", "Deployments", "Builds"]);
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	await expect.element(page.getByRole("option", { name: "Version", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "Run now", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog).toMatchTextContent("Run nightly-backup now?");
	await expect.element(dialog).toMatchTextContent("Runs in us-ca-1");
	await dialog.getByRole("button", { name: "Run now", exact: true }).click();
	await expect.poll(() => api.requests(ResourceService, "triggerJobRun")).toHaveLength(1);
	expect(api.requests(ResourceService, "triggerJobRun")[0]).toMatchObject({
		resourceId: resource.id,
		environmentId: env.id,
	});
	expect(api.requests(ResourceService, "triggerJobRun")[0]?.region).toBeUndefined();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "Pause schedule", exact: true }).click();
	await expect.poll(() => api.requests(ResourceService, "setJobPaused")).toHaveLength(1);
	expect(api.requests(ResourceService, "setJobPaused")[0]).toMatchObject({
		resourceId: resource.id,
		environmentId: env.id,
		paused: true,
	});
});

test("a manual Job displays Manual and queues Run now", async () => {
	const api = jobApi();
	const manual = create(ResourceSchema, {
		...resource,
		environmentStatuses: [
			create(EnvironmentStatusSchema, {
				environmentId: env.id,
				status: ResourceStatus.PAUSED,
				regions: resource.environmentStatuses[0]!.regions,
			}),
		],
	});
	const config = manual.environments[0]?.spec?.spec;
	if (config?.case !== "job") throw new Error("missing job configuration");
	config.value.schedule = "";
	config.value.paused = true;
	const version = create(DeploymentSchema, deployment);
	if (version.spec?.spec.case !== "job") throw new Error("missing job version");
	version.spec.spec.value.schedule = "";
	let triggered = false;
	api.on(ResourceService, {
		getResource: () => ({ resource: manual }),
		listJobRuns: () => ({ runs: [] }),
		triggerJobRun: () => {
			triggered = true;
			return {};
		},
	});
	api.on(DeploymentService, {
		listDeployments: () => ({ deployments: [version] }),
		getDeployment: () => ({ deployment: version }),
	});
	await renderConsole(<Resource />, {
		api,
		route: `${base}/resource/res-1?env=production`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
	});
	await expect.element(page.getByText("Manual", { exact: true }).first()).toBeVisible();
	await expect.element(page.getByText("A run appears here when you press Run now.", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Next run", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText("Schedule paused", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByText("Paused", { exact: true })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Pause schedule", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("menuitem", { name: "Resume schedule", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "Run now", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Run now", exact: true }).click();
	expect(triggered).toBe(true);
});

const IMAGE = "example.invalid/nightly:1";
const jobDefaults = {
	cpu: "100m",
	memory: "128Mi",
	timeoutSeconds: 300,
	retries: 0,
	maxTimeoutSeconds: 3600,
	maxRetries: 5,
};

function draftFixture() {
	const fixture = serviceFixture();
	const created = new Set<string>();
	fixture.api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-job" }) });
	fixture.api.on(ConfigService, { getConfig: () => ({ ...serviceConfig, jobDefaults }) }).on(ResourceService, {
		createResource: () => {
			created.add("job-new");
			return { resourceId: "job-new" };
		},
		deleteResource: (request) => {
			created.delete(request.resourceId);
			return {};
		},
		getResource: (request) => {
			if (request.key.case === "resourceId" && created.has(request.key.value)) return { resource };
			throw new ConnectError("resource not found", Code.NotFound);
		},
	});
	return { ...fixture, created };
}

function draft(edits: JobDraft["edits"] = {}): JobDraft {
	return { type: "job", id: "draft-1", image: IMAGE, name: "nightly", slug: "nightly", createdMs: 0, edits };
}
const saved = () => JSON.parse(localStorage.getItem(key) ?? "[]") as JobDraft[];
const search = (router: { state: { location: { search: string } } }, param: string) =>
	new URLSearchParams(router.state.location.search).get(param);
const drawer = () => page.getByRole("dialog", { name: "nightly", exact: true });
const deploy = () => page.getByRole("button", { name: "Deploy nightly", exact: true });
const east = () => page.getByRole("button", { name: `${EAST} degraded`, exact: true });
const section = (name: string) => page.getByRole("button", { name: new RegExp(`^${name}`) });

async function openDraft(edits: JobDraft["edits"] = {}, fixture = draftFixture()) {
	localStorage.setItem(key, JSON.stringify([draft(edits)]));
	const result = await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await expect.element(deploy()).toBeEnabled();
	return { ...result, ...fixture };
}

test("New job asks for the source and name, and Continue opens a draft that survives a reload", async () => {
	const fixture = draftFixture();
	const first = await renderService(fixture, undefined, `${draftBase}/resources?env=production`);
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	await page.getByRole("menuitem", { name: "New job", exact: true }).click();
	const ask = page.getByRole("dialog", { name: "New job", exact: true });
	const next = ask.getByRole("button", { name: "Continue", exact: true });
	await expect.element(next).toBeDisabled();
	await field("Container image").fill("Not An Image");
	await expect.element(ask.getByText("Use registry/repository:tag or an @sha256 digest.")).toBeVisible();
	await field("Container image").fill(IMAGE);
	await expect.element(field("Name")).toHaveValue("nightly");
	await expect.element(ask.getByRole("textbox")).toHaveLength(2);
	await expect.element(ask.getByRole("group", { name: "Source", exact: true })).toBeVisible();
	await next.click();
	await expect.element(drawer()).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Schedule", exact: true })).toBeVisible();
	const [stored] = saved();
	expect(stored).toMatchObject({ type: "job", image: IMAGE, name: "nightly", slug: "nightly" });
	expect(search(first.router, "draft")).toBe(stored?.id);
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
	await field("Schedule (optional)").fill("0 3 * * *");
	await first.unmount();
	await renderService(draftFixture(), undefined, `${draftBase}/resources?env=production&draft=${stored?.id}`);
	await expect.element(field("Schedule (optional)")).toHaveValue("0 3 * * *");
	await expect.element(field("Container image")).toHaveValue(IMAGE);
});

test("the resources page lists a job draft as a job", async () => {
	localStorage.setItem(key, JSON.stringify([draft()]));
	for (const query of ["env=production", "env=production&status=draft", "env=production&type=job"]) {
		const view = await renderService(draftFixture(), undefined, `${draftBase}/resources?${query}`);
		const jobs = page.getByRole("table", { name: "Jobs", exact: true });
		await expect.element(jobs.getByRole("row").filter({ hasText: "nightly" })).toMatchTextContent("Draft");
		await expect.element(jobs.getByRole("row").filter({ hasText: "nightly" })).toMatchTextContent("Not deployed yet");
		await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toBeInTheDocument();
		await view.unmount();
	}
});

test("the draft's settings reach the new job and its first deployment", async () => {
	const { api, router } = await openDraft();
	await field("Description").fill("Copies the database");
	await field("Schedule (optional)").fill("0 3 * * *");
	await expect.element(page.getByText("At 03:00", { exact: true })).toBeVisible();
	await page.getByRole("combobox", { name: "Time zone", exact: true }).fill("Europe/Berlin");
	const warning = page.getByText("so it must be safe to run more than once", { exact: false });
	await expect.element(warning).not.toBeInTheDocument();
	await east().click();
	await expect.element(warning).toBeVisible();
	await east().click();
	await expect.element(warning).not.toBeInTheDocument();
	await east().click();
	await section("Size of a run").click();
	page.getByRole("slider", { name: "CPU", exact: true }).element().focus();
	await userEvent.keyboard("{End}");
	await section("Variables").click();
	await drawer().getByRole("button", { name: "Add", exact: true }).click();
	await page.getByRole("textbox", { name: "Variable name", exact: true }).fill("TARGET");
	await page.getByRole("textbox", { name: "Value of TARGET", exact: true }).fill("s3");
	await section("Start command").click();
	await page
		.getByRole("group", { name: "Command", exact: true })
		.getByRole("button", { name: "Add", exact: true })
		.click();
	await page.getByRole("textbox", { name: "Command 1", exact: true }).fill("backup");
	await section("Retries and time limit").click();
	await field("Retries").fill("2");
	await field("Time limit (seconds)").fill("600");
	await deploy().click();
	await expect.poll(() => router.state.location.pathname).toBe(`${draftBase}/resource/job-new`);
	expect(search(router, "env")).toBe("production");
	const size = { cpu: "2", memory: "128Mi" };
	const settings = { schedule: "0 3 * * *", timeZone: "Europe/Berlin", retries: 2, timeoutSeconds: 600 };
	expect(api.requests(ResourceService, "createResource")).toMatchObject([
		{
			workspaceId: WORKSPACE,
			environmentId: "env-1",
			name: "nightly",
			description: "Copies the database",
			type: ResourceType.JOB,
			spec: { spec: { case: "job", value: { ...settings, regions: { [REGION]: size, [EAST]: size } } } },
		},
	]);
	expect(api.requests(DeploymentService, "createDeployment")).toMatchObject([
		{
			resourceId: "job-new",
			regions: [REGION, EAST],
			spec: {
				spec: {
					case: "job",
					value: {
						...settings,
						build: { type: "image", image: PINNED },
						regions: { [REGION]: size, [EAST]: size },
						env: { TARGET: "s3" },
						command: ["backup"],
					},
				},
			},
		},
	]);
	expect(saved()).toEqual([]);
});

test("discarding a job draft removes it and closes the panel", async () => {
	const { router } = await openDraft();
	await page.getByRole("button", { name: "Discard draft", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Discard draft", exact: true }).click();
	await expect.poll(() => saved()).toEqual([]);
	await expect.poll(() => search(router, "draft")).toBe(null);
});

test("Deploy opens the section with an invalid value and creates nothing", async () => {
	const { api } = await openDraft({ retries: "9", command: [""] });
	await deploy().click();
	await expect.element(drawer().getByRole("alert").first()).toBeVisible();
	await expect.element(field("Retries")).toHaveValue("9");
	await expect.element(page.getByText("A command entry can't be empty").first()).toBeVisible();
	await expect.element(page.getByText("Retries is between 0 and 5.").first()).toBeVisible();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("a name another resource holds blocks Deploy", async () => {
	const fixture = draftFixture();
	fixture.api.on(ResourceService, { getResource: () => ({ resource: { ...resource, name: "nightly" } }) });
	const { api } = await openDraft({}, fixture);
	await expect.element(page.getByText("already uses this name or slug", { exact: false })).toBeVisible();
	await deploy().click();
	await expect
		.element(drawer().getByRole("alert").filter({ hasText: "nightly already uses this name or slug." }))
		.toBeVisible();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("a rejected deploy removes the job, keeps the draft and can be retried", async () => {
	const fixture = draftFixture();
	let failing = true;
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			if (failing) throw new ConnectError("no capacity", Code.Internal);
			return { deploymentId: "dep-job" };
		},
	});
	const { api, created, router } = await openDraft({}, fixture);
	await deploy().click();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent(`Couldn't deploy ${IMAGE}: No capacity.`);
	expect([...created]).toEqual([]);
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	expect(saved()[0]?.retained).toBeUndefined();
	failing = false;
	await deploy().click();
	await expect.poll(() => router.state.location.pathname).toBe(`${draftBase}/resource/job-new`);
	expect([...created]).toEqual(["job-new"]);
});

test("a deploy with no answer keeps the job, and the draft cannot create another after a reload", async () => {
	const fixture = draftFixture();
	fixture.api.unreachable(DeploymentService, "createDeployment");
	const first = await openDraft({}, fixture);
	await deploy().click();
	await expect
		.element(drawer().getByRole("alert"))
		.toMatchTextContent("The job was created and may have been deployed.");
	expect(fixture.api.requests(ResourceService, "deleteResource")).toHaveLength(0);
	await expect.element(deploy()).toBeDisabled();
	await first.unmount();
	await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await expect
		.element(drawer().getByRole("alert"))
		.toHaveTextContent("The job was created and may have been deployed. Check it before deploying again.");
	await expect.element(deploy()).toBeDisabled();
	await expect
		.element(drawer().getByRole("link", { name: "Open resource", exact: true }))
		.toHaveAttribute("href", `${draftBase}/resource/job-new?env=production`);
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(1);
});

test("a job whose removal failed has no deployment, and the draft deploys again once it is deleted", async () => {
	const fixture = draftFixture();
	fixture.api
		.on(ResourceService, {
			deleteResource: () => {
				throw new ConnectError("down", Code.Unavailable);
			},
		})
		.on(DeploymentService, {
			createDeployment: () => {
				throw new ConnectError("no capacity", Code.Internal);
			},
		});
	const first = await openDraft({}, fixture);
	await deploy().click();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent("The job exists without a deployment.");
	await expect.element(deploy()).toBeDisabled();
	await first.unmount();
	fixture.created.clear();
	await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await expect.element(deploy()).toBeEnabled();
});

test("a job draft deploys when the app domains cannot be listed", async () => {
	const fixture = draftFixture();
	fixture.api.on(DomainService, {
		listAppDomains: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
	});
	await openDraft({}, fixture);
});

test("Deploy waits for the check of whether the name is taken", async () => {
	const fixture = draftFixture();
	const held = holdNameLookups(fixture.api);
	localStorage.setItem(key, JSON.stringify([draft()]));
	await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await lookedUp(fixture.api, "nightly");
	await expect.element(deploy()).toBeDisabled();
	held.release({ resource: undefined });
	await expect.element(deploy()).toBeEnabled();
});

test("a failed check of the name holds Deploy and says so", async () => {
	const fixture = draftFixture();
	fixture.api.on(ResourceService, {
		getResource: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
	});
	localStorage.setItem(key, JSON.stringify([draft()]));
	await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Couldn't check whether this name is taken");
	await expect.element(deploy()).toBeDisabled();
});

test("a reload while the first deployment is being sent cannot create a second job", async () => {
	const fixture = draftFixture();
	const held = fixture.api.hold<{ deploymentId: string }>();
	fixture.api.on(DeploymentService, { createDeployment: async () => await held.response });
	const first = await openDraft({}, fixture);
	await deploy().click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await first.unmount();
	await renderService(fixture, undefined, `${draftBase}/resources?env=production&draft=draft-1`);
	await expect.element(drawer().getByRole("link", { name: "Open resource", exact: true })).toBeVisible();
	await expect.element(deploy()).toBeDisabled();
	held.release({ deploymentId: "dep-job" });
});

test("the Draft filter lists no deployed resource", async () => {
	const fixture = draftFixture();
	const deployed = [
		{ id: "res-web", name: "web", type: ResourceType.SERVICE },
		{ id: "res-report", name: "report", type: ResourceType.JOB },
		{ id: "res-photos", name: "photos", type: ResourceType.BUCKET },
	].map((fields) => create(ResourceSchema, { ...fields, slug: fields.name, workspaceId: WORKSPACE }));
	fixture.api
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: WORKSPACE,
					orgId: "org-1",
					name: "shared",
					resourceCount: deployed.length,
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const resources = deployed.filter((item) => item.type === request.type);
				return { resources, totalCount: resources.length };
			},
		});
	localStorage.setItem(
		key,
		JSON.stringify([
			draft(),
			{ ...draft(), type: "service", id: "draft-2", name: "api", slug: "api" },
			{ type: "bucket", id: "draft-3", name: "uploads", slug: "uploads", createdMs: 0, edits: {} },
		]),
	);
	await renderService(fixture, undefined, `${draftBase}/resources?env=production`);
	const groups = [
		["Services", "web", "api"],
		["Jobs", "report", "nightly"],
		["Buckets", "photos", "uploads"],
	] as const;
	const row = (table: string, name: string) =>
		page.getByRole("table", { name: table, exact: true }).getByRole("row").filter({ hasText: name });
	for (const [table, name] of groups) await expect.element(row(table, name)).toBeVisible();
	await page
		.getByRole("group", { name: "Filter by status" })
		.getByRole("button", { name: /^Draft/ })
		.click();
	for (const [table, name, drafted] of groups) {
		await expect.element(row(table, name)).not.toBeInTheDocument();
		await expect.element(row(table, drafted)).toBeVisible();
	}
});

test("a job left behind stays on its draft when browser storage refuses to save it", async () => {
	const fixture = draftFixture();
	fixture.api.unreachable(DeploymentService, "createDeployment");
	await openDraft({}, fixture);
	const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
		throw new DOMException("full", "QuotaExceededError");
	});
	await deploy().click();
	await expect.element(drawer().getByRole("link", { name: "Open resource", exact: true })).toBeVisible();
	await expect.element(deploy()).toBeDisabled();
	full.mockRestore();
});

test("Deploy latest on a repository job builds it and sends the build without the job's schedule", async () => {
	const api = jobApi()
		.on(GitHubService, {
			listInstallations: () => ({ installations: [], configured: true }),
			getSource: () => ({ source: { repository: "acme/backup", branch: "main", folder: "." }, revision: 1n }),
		})
		.on(BuildService, {
			listBuilds: () => ({}),
			createGitHubBuild: () => ({ build: githubBuild() }),
		});
	api.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-latest" }) });
	await renderConsole(<Resource />, {
		api,
		route: `${base}/resource/res-1?env=production`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
	});
	await page.getByRole("tab", { name: "Deployments", exact: true }).click();
	await page.getByRole("button", { name: "Deploy latest", exact: true }).click();
	await expect.poll(() => api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	const [request] = api.requests(DeploymentService, "createDeployment");
	expect(request?.regions).toEqual(["us-ca-1"]);
	const spec = request?.spec?.spec;
	if (spec?.case !== "job") throw new Error("not a job deployment");
	expect(spec.value.build).toMatchObject({ type: "dockerfile", buildId: "build-1" });
	expect(spec.value.schedule).toBeUndefined();
});
