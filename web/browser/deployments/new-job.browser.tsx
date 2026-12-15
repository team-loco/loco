import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { JobMissedReason, JobRunOutcome, JobRunTrigger } from "@gen/loco/deployment/v1/job_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentSchema, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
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
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { NewJob } from "@/pages/resources/NewJob";
import { Resource } from "@/pages/Resource";
import { FakeApi, renderApp, renderConsole } from "../fixture";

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
async function form(api = jobApi()) {
	return await renderApp(
		<NewJob orgId="org-1" workspaceId="ws-1" env={env} loading={false} onClose={() => undefined} />,
		{ api },
	);
}

test("the schedule describes its time and warns only when more than one region is selected", async () => {
	await form();
	await field("Container image").fill("example.invalid/backup:1");
	await field("Schedule (optional)").fill("0 3 * * *");
	await expect.element(page.getByText("At 03:00", { exact: true })).toBeVisible();
	const warning = page.getByText("so it must be safe to run more than once", { exact: false });
	await expect.element(warning).not.toBeInTheDocument();
	await page.getByRole("button", { name: "us-va-1", exact: true }).click();
	await expect.element(warning).toBeVisible();
	await page.getByRole("button", { name: "us-va-1", exact: true }).click();
	await expect.element(warning).not.toBeInTheDocument();
});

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

test("creation waits for workspace names before enabling submission", async () => {
	const api = jobApi();
	const held = holdNameLookups(api);
	await form(api);
	await field("Container image").fill("example.invalid/other:1");
	await lookedUp(api, "other");
	const submit = page.getByRole("button", { name: "Create job", exact: true });
	await expect.element(submit).toBeDisabled();
	held.release({ resource: undefined });
	await expect.element(submit).toBeEnabled();
});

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
		environmentStatuses: [create(EnvironmentStatusSchema, { environmentId: env.id, status: ResourceStatus.PAUSED })],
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

async function createJob(failDeployment: (api: FakeApi) => void) {
	const api = jobApi().on(ResourceService, {
		createResource: () => ({ resourceId: "job-new" }),
		deleteResource: () => ({}),
	});
	failDeployment(api);
	await form(api);
	await field("Container image").fill("example.invalid/nightly:1");
	await page.getByRole("button", { name: "Create job", exact: true }).click();
	return api;
}

test("a job whose first deploy the API rejected is removed again", async () => {
	const api = await createJob((fake) => {
		fake.on(DeploymentService, {
			createDeployment: () => {
				throw new ConnectError("no capacity", Code.Internal);
			},
		});
	});
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn't create the job");
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	await expect.element(page.getByRole("link", { name: "Open it", exact: true })).not.toBeInTheDocument();
});

test("a job whose first deploy got no answer is kept and cannot be created again", async () => {
	const api = await createJob((fake) => {
		fake.unreachable(DeploymentService, "createDeployment");
	});
	const alert = page.getByRole("alert");
	await expect.element(alert).toMatchTextContent("Couldn't confirm the deployment");
	await expect.element(alert).toMatchTextContent("The job was created and may have been deployed.");
	await expect.element(alert).not.toMatchTextContent("exists without a deployment");
	expect(api.requests(ResourceService, "deleteResource")).toHaveLength(0);
	await expect.element(page.getByRole("link", { name: "Open it", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Create job", exact: true })).toBeDisabled();
	expect(api.requests(ResourceService, "createResource")).toHaveLength(1);
});

test("a job left behind by a rejected deploy whose removal failed says it has no deployment", async () => {
	const api = jobApi()
		.on(ResourceService, {
			createResource: () => ({ resourceId: "job-new" }),
			deleteResource: () => {
				throw new ConnectError("down", Code.Unavailable);
			},
		})
		.on(DeploymentService, {
			createDeployment: () => {
				throw new ConnectError("no capacity", Code.Internal);
			},
		});
	await form(api);
	await field("Container image").fill("example.invalid/nightly:1");
	await page.getByRole("button", { name: "Create job", exact: true }).click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("The job exists without a deployment.");
});
