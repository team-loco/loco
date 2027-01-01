import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
	ProblemSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EventSchema, EventService, type Event } from "@gen/loco/event/v1/event_pb";
import {
	type GetResourceRequest,
	ProblemSeverity,
	ResourceService,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test, vi, onTestFinished } from "vitest";
import { page, userEvent } from "vitest/browser";
import { holdIntervals, renderConsole } from "../fixture";
import { toast } from "@/lib/toast";
import { base, eventsApi } from "./activity-fixture";

const resources = Array.from({ length: 8 }, (_, i) => ({
	id: `res-${i + 1}`,
	workspaceId: "wks-1",
	name: `svc-${i + 1}`,
	slug: `svc-${i + 1}`,
}));
function drawerApi() {
	const deployments = resources.map((resource, i) =>
		create(DeploymentSchema, {
			id: `dep-${i + 1}`,
			resourceId: resource.id,
			environmentId: "env-1",
			status: DeploymentStatus.RUNNING,
			createdAt: timestampFromMs(Date.now() - 600000 - i * 1000),
			updatedAt: timestampFromMs(Date.now() - 600000),
			placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
			spec: {
				spec: {
					case: "service",
					value: {
						build: { type: "image", image: "example.invalid/evidence:fixture" },
						port: 8080,
						regions: {
							"us-ca-1": { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 },
						},
					},
				},
			},
		}),
	);
	const events = ["resource.degraded", "resource.recovered"].map((type, i) =>
		create(EventSchema, {
			id: `event-${i}`,
			type,
			resourceId: "res-1",
			resourceName: "svc-1",
			resourceSlug: "svc-1",
			environmentId: "env-1",
			workspaceId: "wks-1",
			orgId: "org-1",
			title: i === 0 ? "Degraded in us-ca-1" : "Recovered in us-ca-1",
			severity: i === 0 ? "warning" : "normal",
			region: "us-ca-1",
			reason: "out_of_memory",
			occurredAt: timestampFromMs(Date.now() - i * 60000),
		}),
	);
	const api = eventsApi()
		.on(ResourceService, {
			listWorkspaceResources: (request) => ({ resources: resources.filter((r) => r.name.includes(request.query)) }),
			getResource: (request) => ({
				resource: resources.find((r) =>
					request.key.case === "slugKey" ? r.slug === request.key.value.slug : r.id === request.key.value,
				),
			}),
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments }) })
		.on(EventService, {
			listEvents: (request) => ({
				events: events.filter(
					(event) => request.resourceIds.length === 0 || request.resourceIds.includes(event.resourceId),
				),
			}),
		});
	return { api, deployments, events };
}
async function setup(api: ReturnType<typeof drawerApi>["api"], search = "") {
	onTestFinished(() => {
		toast.dismiss();
	});
	await page.viewport(1280, 900);
	return await renderConsole(<h1>Workspace</h1>, {
		api,
		route: `${base}?env=production${search}`,
		path: "/org/:orgId/wks/:workspaceId/*",
	});
}
const drawer = () => page.getByRole("dialog", { name: "Workspace activity", exact: true });

test("the activity drawer defers deployment reads, pages cards and filters by warning and resource", async () => {
	const { api } = drawerApi();
	const { router } = await setup(api);
	await expect.element(page.getByRole("heading", { name: "Workspace", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(EventService, "listEvents").length).toBeGreaterThan(0);
	await page.getByRole("button", { name: /Owner$/ }).click();
	await expect.element(page.getByRole("menuitem", { name: "Account settings", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	expect(api.requests(DeploymentService, "listDeployments")).toHaveLength(0);
	await page.getByRole("button", { name: /^Workspace activity,/ }).click();
	await expect.element(drawer().getByText("Degraded in us-ca-1", { exact: true })).toBeVisible();
	await expect.element(drawer().getByText("Recovered in us-ca-1", { exact: true })).toBeVisible();
	await expect.element(drawer().getByText("Deployed", { exact: true })).toHaveLength(6);
	await expect.element(drawer().getByText("Deploy fixture", { exact: true }).first()).toBeVisible();
	await drawer().getByRole("button", { name: "Show 2 more", exact: true }).click();
	await expect.element(drawer().getByText("Deployed", { exact: true })).toHaveLength(8);
	await expect.element(drawer().getByRole("button", { name: "Show 2 more", exact: true })).not.toBeInTheDocument();
	await drawer().getByRole("button", { name: "Warnings", exact: true }).click();
	expect(new URLSearchParams(router.state.location.search).get("activity-level")).toBe("warn");
	await expect.element(drawer().getByText("Recovered in us-ca-1", { exact: true })).not.toBeInTheDocument();
	await expect.element(drawer().getByText("Degraded in us-ca-1", { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Resource", exact: true }).click();
	await page.getByRole("combobox").fill("svc-2");
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").at(-1)?.query).toBe("svc-2");
	await expect.element(page.getByRole("option", { name: "svc-1", exact: true })).not.toBeInTheDocument();
	await page.getByRole("option", { name: "svc-2", exact: true }).click();
	const scoped = page.getByRole("dialog", { name: "svc-2 activity", exact: true });
	await expect.element(scoped).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("activity")).toBe("svc-2");
	await expect.element(scoped.getByText("No warnings.", { exact: true })).toBeVisible();
	expect(api.requests(EventService, "listEvents").at(-1)).toMatchObject({ resourceIds: ["res-2"] });
	await scoped.getByRole("button", { name: "All", exact: true }).click();
	const close = page.getByRole("button", { name: "Close workspace activity", exact: true });
	await close.hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toContain("Close");
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toContain("esc");
	await close.click();
	await expect.element(scoped).not.toBeInTheDocument();
});

test("deploy checks start from the API's cursor and a failed one is repeated from the same cursor", async () => {
	holdIntervals();
	const { api } = drawerApi();
	let failed = false;
	api.on(EventService, {
		listEvents: ({ followCursor }) => {
			if (followCursor !== "" && !failed) {
				failed = true;
				throw new ConnectError("dropped", Code.Unavailable);
			}
			return { events: [], followCursor: "boundary-7" };
		},
	});
	await setup(api);
	const checks = () => api.requests(EventService, "listEvents").filter((request) => request.followCursor !== "");
	await expect.poll(() => api.requests(EventService, "listEvents").length).toBe(1);
	await vi.advanceTimersByTimeAsync(5_000);
	await expect.poll(() => checks().length).toBe(1);
	await vi.advanceTimersByTimeAsync(5_000);
	await expect.poll(() => checks().length).toBe(2);
	for (const check of checks()) {
		expect(check).toMatchObject({ followCursor: "boundary-7", environmentId: "env-1" });
		expect(check.types).toContain("deployment.failed");
		expect(check.startTime).toBeUndefined();
	}
	expect(api.requests(EventService, "listEvents").filter((request) => request.pageSize === 1)).toHaveLength(1);
});

test("a tab that becomes visible refetches deployments after the new history position is known", async () => {
	const { api } = drawerApi();
	const boundary = api.hold<{ events: never[]; followCursor: string }>();
	let held = false;
	api.on(EventService, {
		listEvents: async () => (held ? await boundary.response : { events: [], followCursor: "boundary-1" }),
	});
	await setup(api, "&activity=");
	await expect.element(drawer()).toBeVisible();
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(0);
	const hidden = vi.spyOn(document, "hidden", "get");
	onTestFinished(() => {
		hidden.mockRestore();
	});
	hidden.mockReturnValue(true);
	document.dispatchEvent(new Event("visibilitychange"));
	held = true;
	const before = api.requests(DeploymentService, "listDeployments").length;
	hidden.mockReturnValue(false);
	document.dispatchEvent(new Event("visibilitychange"));
	await expect.poll(() => api.requests(EventService, "listEvents").length).toBeGreaterThan(0);
	await new Promise((resolve) => setTimeout(resolve, 300));
	expect(api.requests(DeploymentService, "listDeployments")).toHaveLength(before);
	boundary.release({ events: [], followCursor: "boundary-2" });
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(before);
});

test("a tab opened in the background refetches deployments when it is first shown", async () => {
	const { api } = drawerApi();
	api.on(EventService, { listEvents: () => ({ events: [], followCursor: "boundary-1" }) });
	const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
	onTestFinished(() => {
		hidden.mockRestore();
	});
	await setup(api, "&activity=");
	await expect.element(drawer()).toBeVisible();
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(0);
	const before = api.requests(DeploymentService, "listDeployments").length;
	hidden.mockReturnValue(false);
	document.dispatchEvent(new Event("visibilitychange"));
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(before);
});

test("deployments refetch once a failed first history read succeeds on retry", async () => {
	holdIntervals();
	const { api } = drawerApi();
	const first = api.hold<never>();
	let reads = 0;
	api.on(EventService, {
		listEvents: async (request) => {
			const boundaryRead = request.pageSize === 1 && request.types.length === 0 && !request.includeFacets;
			if (boundaryRead && (reads += 1) === 1) return await first.response;
			return { events: [], followCursor: "boundary-9" };
		},
	});
	await setup(api, "&activity=");
	await expect.poll(() => reads).toBe(1);
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(0);
	const before = api.requests(DeploymentService, "listDeployments").length;
	first.fail(new ConnectError("unavailable", Code.Unavailable));
	await expect
		.poll(async () => {
			await vi.advanceTimersByTimeAsync(5_000);
			return reads;
		})
		.toBeGreaterThan(1);
	await expect.poll(() => api.requests(DeploymentService, "listDeployments").length).toBeGreaterThan(before);
});

test("the activity drawer counts and lists the environment's problems from the server", async () => {
	const { api } = drawerApi();
	const problem = (resource: (typeof resources)[number], status: ResourceStatus, placementStatus: PlacementStatus) => ({
		resourceId: resource.id,
		name: resource.name,
		slug: resource.slug,
		description: `${resource.name} service`,
		region: "us-ca-1",
		status,
		placementStatus,
		message: `${resource.name} is unwell`,
		since: timestampFromMs(Date.now() - 3 * 3600_000),
	});
	const problems = [
		problem(resources[0]!, ResourceStatus.DEGRADED, PlacementStatus.FAILED),
		problem(resources[1]!, ResourceStatus.UNAVAILABLE, PlacementStatus.DEGRADED),
	];
	api.on(ResourceService, {
		listEnvironmentProblems: (request) => ({
			resourceCount: 2,
			problems:
				request.pageSize === 1
					? []
					: problems.filter((p) => request.resourceId === "" || p.resourceId === request.resourceId),
		}),
	});
	await setup(api);
	await expect.element(page.getByRole("button", { name: "Workspace activity, 2 active", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Workspace activity, 2 active", exact: true }).click();
	const first = drawer().getByRole("listitem").filter({ hasText: "svc-1 is unwell" });
	await expect.element(first.getByText("started 3h ago", { exact: true })).toBeVisible();
	await expect.element(first.getByText("Update failed, previous version still serving")).toBeVisible();
	await expect.element(first.getByText("us-ca-1", { exact: true })).toBeVisible();
	const second = drawer().getByRole("listitem").filter({ hasText: "svc-2 is unwell" });
	await expect.element(second.getByText("Unavailable", { exact: true })).toBeVisible();
	await expect.element(second.getByText("Update failed", { exact: false })).not.toBeInTheDocument();
	await drawer().getByRole("button", { name: "Resource", exact: true }).click();
	await page.getByRole("option", { name: "svc-2", exact: true }).click();
	await expect.element(page.getByText("svc-1 is unwell", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText("svc-2 is unwell", { exact: true })).toBeVisible();
	expect(api.requests(ResourceService, "listEnvironmentProblems").at(-1)).toMatchObject({
		resourceId: "res-2",
	});
});

const unwell = {
	resourceId: "res-1",
	name: "svc-1",
	slug: "svc-1",
	region: "us-ca-1",
	status: ResourceStatus.DEGRADED,
	message: "svc-1 is unwell",
};

test("the activity drawer keeps saying a list couldn't load while it retries", async () => {
	const { api } = drawerApi();
	const retried = api.hold<{ resourceCount: number; problems: (typeof unwell)[] }>();
	let reads = 0;
	api
		.on(ResourceService, {
			listEnvironmentProblems: async (request) => {
				if (request.pageSize === 1) return { resourceCount: 1 };
				reads += 1;
				if (reads === 1) throw new ConnectError("boom", Code.Internal);
				return await retried.response;
			},
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments: [] }) })
		.on(EventService, { listEvents: () => ({ events: [] }) });
	await setup(api, "&activity=");
	const alert = drawer().getByRole("alert");
	const empty = drawer().getByText("Nothing here yet.", { exact: true });
	await expect.element(alert).toMatchTextContent("Couldn’t load problems");
	await expect.element(empty).not.toBeVisible();
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => reads).toBe(2);
	const retrying = alert.getByRole("button", { name: /Retrying$/ });
	await expect.element(retrying).toHaveAttribute("aria-disabled", "true");
	await expect.element(retrying).toHaveFocus();
	await expect.element(alert).toMatchTextContent("Couldn’t load problems");
	await expect.element(empty).not.toBeInTheDocument();
	retried.release({ resourceCount: 1, problems: [unwell] });
	await expect.element(drawer().getByText("svc-1 is unwell", { exact: true })).toBeVisible();
	await expect.element(alert).not.toBeInTheDocument();
});

test("the activity drawer names every list that couldn't load in one alert", async () => {
	const { api } = drawerApi();
	let failing = true;
	const fail = () => {
		if (failing) throw new ConnectError("boom", Code.Internal);
	};
	api
		.on(ResourceService, {
			listEnvironmentProblems: (request) => {
				if (request.pageSize !== 1) fail();
				return { resourceCount: 1, problems: request.pageSize === 1 ? [] : [unwell] };
			},
		})
		.on(DeploymentService, {
			listDeployments: () => {
				fail();
				return { deployments: [] };
			},
		})
		.on(EventService, {
			listEvents: () => {
				fail();
				return { events: [] };
			},
		});
	await setup(api, "&activity=");
	const alert = drawer().getByRole("alert");
	await expect.element(alert).toHaveLength(1);
	await expect.element(alert).toMatchTextContent("Couldn’t load problems, deployments, and events");
	failing = false;
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(drawer().getByText("svc-1 is unwell", { exact: true })).toBeVisible();
	await expect.element(alert).not.toBeInTheDocument();
});

const findResource = (request: GetResourceRequest) => ({
	resource: resources.find((r) =>
		request.key.case === "slugKey" ? r.slug === request.key.value.slug : r.id === request.key.value,
	),
});

test("the activity drawer shows no other resource's activity while its resource couldn't load", async () => {
	const { api } = drawerApi();
	let failing = true;
	api.on(ResourceService, {
		getResource: (request) => {
			if (failing && request.key.case === "slugKey") throw new ConnectError("boom", Code.Internal);
			return findResource(request);
		},
		listEnvironmentProblems: (request) =>
			request.resourceId === "" ? { resourceCount: 1, problems: [unwell], nextPageToken: "2" } : { problems: [] },
	});
	await setup(api, "&activity=");
	await expect.element(drawer().getByText("svc-1 is unwell", { exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("button", { name: "Show more problems", exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Resource", exact: true }).click();
	await page.getByRole("option", { name: "svc-2", exact: true }).click();
	const scoped = page.getByRole("dialog", { name: "svc-2 activity", exact: true });
	const alert = scoped.getByRole("alert");
	await expect.element(alert).toMatchTextContent("Couldn’t load this resource");
	await expect.element(scoped.getByRole("button", { name: "svc-2", exact: true })).toBeVisible();
	await expect.element(scoped.getByText("svc-1", { exact: false })).not.toBeInTheDocument();
	await expect.element(scoped.getByRole("button", { name: "Show more problems", exact: true })).not.toBeInTheDocument();
	await expect.element(scoped.getByText("Deployed", { exact: true })).not.toBeInTheDocument();
	failing = false;
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(scoped.getByText("Deployed", { exact: true })).toHaveLength(1);
	await expect.element(scoped.getByText("svc-1", { exact: false })).not.toBeInTheDocument();
	await expect.element(alert).not.toBeInTheDocument();
});

test("the activity drawer shows that a newly chosen resource and its events are loading", async () => {
	const { api, events } = drawerApi();
	const resource = api.hold<{ resource: (typeof resources)[number] }>();
	const scopedEvents = api.hold<{ events: typeof events }>();
	api
		.on(ResourceService, {
			getResource: async (request) =>
				request.key.case === "slugKey" ? await resource.response : findResource(request),
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments: [] }) })
		.on(EventService, {
			listEvents: async (request) => (request.resourceIds.length === 0 ? { events } : await scopedEvents.response),
		});
	await setup(api, "&activity=");
	await expect.element(drawer().getByText("Degraded in us-ca-1", { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Resource", exact: true }).click();
	await page.getByRole("option", { name: "svc-2", exact: true }).click();
	const scoped = page.getByRole("dialog", { name: "svc-2 activity", exact: true });
	const loading = scoped.getByRole("status", { name: "Loading activity", exact: true });
	await expect.element(loading).toBeVisible();
	resource.release({ resource: resources[1]! });
	await expect.poll(() => api.requests(EventService, "listEvents").at(-1)?.resourceIds).toEqual(["res-2"]);
	await expect.element(loading).toBeVisible();
	await expect.element(scoped.getByText("Degraded in us-ca-1", { exact: true })).not.toBeInTheDocument();
	scopedEvents.release({ events: [] });
	await expect.element(scoped.getByText("Nothing here yet.", { exact: true })).toBeVisible();
	await expect.element(loading).not.toBeInTheDocument();
});

test("the activity drawer says that a resource doesn't exist, and its filter can be cleared", async () => {
	const { api } = drawerApi();
	api.on(ResourceService, {
		getResource: (request) => {
			if (request.key.case === "slugKey") throw new ConnectError("resource not found", Code.NotFound);
			return findResource(request);
		},
	});
	await setup(api, "&activity=gone");
	const scoped = page.getByRole("dialog", { name: "gone activity", exact: true });
	await expect.element(scoped.getByText("Resource not found", { exact: true })).toBeVisible();
	await expect.element(scoped.getByRole("button", { name: "Retry", exact: true })).not.toBeInTheDocument();
	await expect.element(scoped.getByText("Deployed", { exact: true })).not.toBeInTheDocument();
	await scoped.getByRole("button", { name: "Clear resource filter", exact: true }).click();
	await expect.element(drawer().getByText("Deployed", { exact: true })).toHaveLength(6);
});

test("the activity drawer says deployments are missing when their resource couldn't load, unless it is deleted", async () => {
	const { api } = drawerApi();
	const deleted = api.hold<never>();
	let failing = true;
	let deletedReads = 0;
	api.on(ResourceService, {
		getResource: async (request) => {
			if (request.key.value === "res-1") {
				deletedReads += 1;
				if (deletedReads > 1) return await deleted.response;
				throw new ConnectError("permission denied", Code.PermissionDenied);
			}
			if (failing && request.key.value === "res-2") throw new ConnectError("boom", Code.Internal);
			return findResource(request);
		},
	});
	const { queryClient } = await setup(api, "&activity=");
	const alert = drawer().getByRole("alert");
	await expect.element(alert).toMatchTextContent("Couldn’t load deployments");
	await expect.element(drawer().getByText("Deployed", { exact: true })).toHaveLength(6);
	await expect.element(drawer().getByRole("button", { name: /^Show \d+ more$/ })).not.toBeInTheDocument();
	failing = false;
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(drawer().getByRole("button", { name: "Show 1 more", exact: true })).toBeVisible();
	await expect.element(alert).not.toBeInTheDocument();
	expect(deletedReads).toBe(1);
	void queryClient.invalidateQueries();
	await expect.poll(() => deletedReads).toBe(2);
	await expect.element(alert).not.toBeInTheDocument();
});

test("retrying a failed page of problems loads that page", async () => {
	const { api } = drawerApi();
	let pageReads = 0;
	api.on(ResourceService, {
		listEnvironmentProblems: (request) => {
			if (request.pageSize === 1) return { resourceCount: 2 };
			if (request.pageToken === "") return { resourceCount: 2, problems: [unwell], nextPageToken: "next" };
			pageReads += 1;
			if (pageReads === 1) throw new ConnectError("boom", Code.Internal);
			return {
				resourceCount: 2,
				problems: [{ ...unwell, resourceId: "res-2", name: "svc-2", slug: "svc-2", message: "svc-2 is unwell" }],
			};
		},
	});
	await setup(api, "&activity=");
	await drawer().getByRole("button", { name: "Show more problems", exact: true }).click();
	const alert = drawer().getByRole("alert");
	await expect.element(alert).toMatchTextContent("Couldn’t load problems");
	await expect.element(drawer().getByText("svc-1 is unwell", { exact: true })).toBeVisible();
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(drawer().getByText("svc-2 is unwell", { exact: true })).toBeVisible();
	await expect.element(alert).not.toBeInTheDocument();
});

test("a running deployment leaves its problem to the problem card", async () => {
	const { api, deployments } = drawerApi();
	const message = "A replica didn't stop after SIGTERM and was killed.";
	deployments[2]!.placements[0]!.problem = create(ProblemSchema, { reason: "unclean_shutdown", message });
	const resource = resources[2]!;
	api.on(ResourceService, {
		listEnvironmentProblems: (request) => ({
			resourceCount: 1,
			problems:
				request.pageSize === 1
					? []
					: [
							{
								resourceId: resource.id,
								name: resource.name,
								slug: resource.slug,
								region: "us-ca-1",
								status: ResourceStatus.HEALTHY,
								placementStatus: PlacementStatus.RUNNING,
								severity: ProblemSeverity.ERROR,
								message,
							},
						],
		}),
	});
	await setup(api);
	await page.getByRole("button", { name: "Workspace activity, 1 active", exact: true }).click();
	await drawer().getByRole("button", { name: "Resource", exact: true }).click();
	await page.getByRole("option", { name: resource.name, exact: true }).click();
	const scoped = page.getByRole("dialog", { name: `${resource.name} activity`, exact: true });
	await expect.element(scoped.getByText("Running", { exact: true })).toBeVisible();
	// "Healthy" is the problem card's status.
	await expect.element(scoped.getByText("Healthy", { exact: true })).toBeVisible();
	expect(scoped.getByText(message).elements()).toHaveLength(1);
});

test("the activity drawer pages problems and names an event's resource beyond the first page of resources", async () => {
	const { api, events } = drawerApi();
	const many = Array.from({ length: 205 }, (_, i) => ({
		id: `res-${i + 1}`,
		workspaceId: "wks-1",
		name: `svc-${String(i + 1).padStart(3, "0")}`,
		slug: `svc-${String(i + 1).padStart(3, "0")}`,
	}));
	const late = many[204]!;
	events.push(
		create(EventSchema, {
			id: "late",
			type: "resource.degraded",
			resourceId: late.id,
			resourceName: late.name,
			resourceSlug: late.slug,
			environmentId: "env-1",
			workspaceId: "wks-1",
			orgId: "org-1",
			title: "Degraded late",
			severity: "warning",
			occurredAt: timestampFromMs(Date.now()),
		}),
	);
	const problem = (i: number) => ({
		resourceId: many[i]!.id,
		name: many[i]!.name,
		slug: many[i]!.slug,
		description: "",
		region: "us-ca-1",
		status: ResourceStatus.DEGRADED,
		placementStatus: PlacementStatus.RUNNING,
		message: `${many[i]!.name} is unwell`,
	});
	api.on(ResourceService, {
		listWorkspaceResources: (request) => ({ resources: many.slice(0, request.pageSize) }),
		listEnvironmentProblems: (request) => ({
			resourceCount: 2,
			problems: request.pageToken === "" ? [problem(0)] : [problem(1)],
			nextPageToken: request.pageToken === "" ? "next" : "",
		}),
	});
	await setup(api);
	await page.getByRole("button", { name: /^Workspace activity,/ }).click();
	await expect.element(drawer().getByText("svc-001 is unwell", { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Show more problems", exact: true }).click();
	await expect.element(drawer().getByText("svc-002 is unwell", { exact: true })).toBeVisible();
	await expect
		.element(drawer().getByRole("button", { name: "Show more problems", exact: true }))
		.not.toBeInTheDocument();
	const lateCard = drawer().getByRole("listitem").filter({ hasText: "Degraded late" });
	await expect.element(lateCard.getByRole("link", { name: "svc-205" })).toBeVisible();
	await expect
		.element(lateCard.getByRole("link", { name: "Logs" }))
		.toHaveAttribute("href", expect.stringContaining("svc-205"));
});

test("the activity drawer's resource filter names a resource beyond the first page of resources", async () => {
	const { api } = drawerApi();
	const many = Array.from({ length: 205 }, (_, i) => {
		const slug = `svc-${String(i + 1).padStart(3, "0")}`;
		return { id: `res-${i + 1}`, workspaceId: "wks-1", name: slug, slug };
	});
	api.on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: many.filter((r) => r.slug.includes(request.query)).slice(0, request.pageSize),
		}),
		getResource: (request) => ({
			resource: many.find((r) => request.key.case === "slugKey" && r.slug === request.key.value.slug),
		}),
	});
	await setup(api, "&activity=svc-205");
	const scoped = page.getByRole("dialog", { name: "svc-205 activity", exact: true });
	await expect.element(scoped.getByRole("button", { name: "svc-205", exact: true })).toBeVisible();
	await scoped.getByRole("button", { name: "svc-205", exact: true }).click();
	await expect.element(page.getByRole("option", { name: "svc-205", exact: true })).toBeVisible();
	await page.getByRole("combobox").fill("svc-001");
	await expect.element(page.getByRole("option", { name: "svc-001", exact: true })).toBeVisible();
	await expect.element(page.getByRole("option", { name: "svc-205", exact: true })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	expect(api.requests(ResourceService, "listEnvironmentProblems").at(-1)).toMatchObject({ resourceId: "res-205" });
});

test("warning toasts expire while failed deployments persist", async () => {
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
	try {
		const { api, deployments } = drawerApi();
		let saved: Event[] = [];
		api.on(EventService, {
			listEvents: ({ followCursor }) => ({
				events: followCursor === "" ? [] : saved,
				followCursor: "cursor",
			}),
		});
		await setup(api);
		await expect.poll(() => api.requests(EventService, "listEvents").length).toBeGreaterThan(0);
		deployments[1]!.status = DeploymentStatus.FAILED;
		deployments[1]!.updatedAt = timestampFromMs(Date.now());
		saved = [
			create(EventSchema, {
				id: "degraded",
				type: "resource.degraded",
				resourceId: "res-3",
				resourceName: "svc-3",
				environmentId: "env-1",
				reason: "out_of_memory",
				message: "The service ran out of memory.",
			}),
			create(EventSchema, {
				type: "deployment.failed",
				resourceId: "res-2",
				environmentId: "env-1",
			}),
		];
		await vi.advanceTimersByTimeAsync(5_000);
		saved = [];
		const warning = page.getByText("The service ran out of memory.", { exact: true });
		const failure = page.getByText("svc-2 deploy failed", { exact: false });
		await expect.element(warning).toBeVisible();
		await expect.element(failure).toBeVisible();
		await userEvent.pointer({ coords: { x: 0, y: 0 } });
		await vi.advanceTimersByTimeAsync(20000);
		await expect.element(warning).not.toBeInTheDocument();
		await expect.element(failure).toBeVisible();
	} finally {
		vi.useRealTimers();
	}
});
