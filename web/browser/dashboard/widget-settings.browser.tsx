import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import {
	ResourceSchema,
	ResourceService,
	ResourceType,
	type ListWorkspaceResourcesRequest,
} from "@gen/loco/resource/v1/resource_pb";
import {
	DashboardWidgetSchema,
	DeploymentsFilter,
	ErrorStatuses,
	type DashboardWidget,
} from "@gen/loco/user/v1/preferences_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, desktop, lastName, longName, resources, setup } from "./dashboard-fixture";

const GONE = "00000000-0000-4000-8000-0000000000ff";

const button = (name: string | RegExp) => page.getByRole("button", { name, exact: true });
const section = (name: string) => page.getByRole("region", { name, exact: true });
const card = (name: string) => page.getByRole("group", { name: new RegExp(`^${name}: `) });
const bar = () => page.getByText(/unsaved changes?$/);

function widget(
	id: string,
	settings: NonNullable<MessageInitShape<typeof DashboardWidgetSchema>["settings"]>,
	more: { columns?: number; rangeSeconds?: number } = {},
): DashboardWidget {
	return create(DashboardWidgetSchema, { id, columns: 6, ...more, settings });
}

/** Whether the server would list the resource for this request. */
function listed(resource: (typeof resources)[number], request: ListWorkspaceResourcesRequest): boolean {
	if (request.type !== ResourceType.UNSPECIFIED && resource.type !== request.type) return false;
	if (request.resourceIds.length > 0 && !request.resourceIds.includes(resource.id)) return false;
	return resource.name.includes(request.query);
}

/** The fixture's two resources, looked up by id and by name as the server does. */
function api(layout: DashboardWidget[]) {
	const fake = dashboardApi().on(ResourceService, {
		listWorkspaceResources: (request) => {
			const found = resources.filter((r) => listed(r, request));
			return { resources: found, totalCount: found.length };
		},
	});
	fake.preferences.dashboards.set("env-1", layout);
	return fake;
}

const saved = (fake: ReturnType<typeof api>) => fake.preferences.dashboards.get("env-1")!;

async function open(layout: DashboardWidget[], fake = api(layout)) {
	await setup("dashboard", desktop, fake);
	return fake;
}

const metrics = (fake: ReturnType<typeof api>) => fake.requests(ObservabilityService, "queryMetrics");
const spanSeconds = (request: ReturnType<typeof metrics>[number]) =>
	Number(request.params!.endTime!.seconds - request.params!.startTime!.seconds);

test("settings are a draft: the preview obeys them, and Save stores them", async () => {
	const fake = await open([widget("b", { case: "builds", value: { rows: 5 } })]);
	await button("Customize").click();
	await button("Builds settings").click();
	await button("Failed only").click();
	await button("Increase rows shown").click();
	await expect.element(bar()).toMatchTextContent("1 unsaved change");
	await expect.poll(() => fake.requests(BuildService, "listBuilds").at(-1)?.statuses).toEqual([BuildStatus.FAILED]);
	await button("Close").click();
	await expect.element(section("Builds")).toMatchTextContent("No failed builds in production");
	await button("Save").click();
	await expect.element(button("Customize")).toBeVisible();
	expect(saved(fake)[0]!.settings.value).toMatchObject({ failedOnly: true, rows: 6 });
});

test("Discard drops a setting", async () => {
	const fake = await open([widget("b", { case: "builds", value: { rows: 5 } })]);
	await button("Customize").click();
	await button("Builds settings").click();
	await button("Failed only").click();
	await button("Close").click();
	await button("Discard").click();
	await expect.element(section("Builds")).toMatchTextContent("No builds in production");
	expect(saved(fake)[0]!.settings.value).toMatchObject({ failedOnly: false });
});

test("a resource found by the server's search narrows the widget, and the card says so", async () => {
	const fake = await open([widget("r", { case: "requests", value: {} }, { columns: 3 })]);
	await button("Customize").click();
	await button("Requests settings").click();
	await page.getByRole("combobox", { name: "Add to resources" }).fill("second");
	await page.getByRole("option", { name: lastName }).click();
	await expect
		.poll(() => fake.requests(ResourceService, "listWorkspaceResources").map((r) => r.query))
		.toContain("second");
	await expect.poll(() => metrics(fake).at(-1)?.scope?.resourceIds).toEqual(["res-1"]);
	await button("Close").click();
	await expect.element(card("Requests")).toMatchTextContent(`Only${lastName}`);
});

test("a widget whose resources are all gone asks for nothing and can be cleared", async () => {
	const fake = await open([
		widget("r", { case: "requests", value: { resourceIds: [GONE] } }, { columns: 3 }),
		widget("b", { case: "builds", value: { rows: 5, resourceIds: [GONE] } }),
		widget("e", { case: "errorEvents", value: { rows: 5, resourceIds: [GONE] } }),
		widget("j", { case: "jobs", value: { resourceIds: [GONE] } }),
	]);
	for (const name of ["Builds", "Error events", "Jobs"])
		await expect.element(section(name)).toMatchTextContent("The chosen resources are unavailable");
	await expect.element(card("Requests")).toMatchTextContent("Unavailable1 resource");
	// An empty list means every resource, so none of these may be sent.
	expect(metrics(fake)).toHaveLength(0);
	expect(fake.requests(BuildService, "listBuilds")).toHaveLength(0);
	expect(fake.requests(EventService, "listEvents").filter((r) => r.filter !== undefined)).toHaveLength(0);

	await button("Customize").click();
	await button("Builds settings").click();
	await button("Remove unavailable resource").click();
	await button("Close").click();
	await expect.element(section("Builds")).toMatchTextContent("No builds in production");
});

test("a partly gone selection shows what is left", async () => {
	const fake = await open([widget("b", { case: "builds", value: { rows: 5, resourceIds: [GONE, "res-0"] } })]);
	await expect.element(section("Builds")).toMatchTextContent(`Only${longName}`);
	await expect.element(section("Builds")).toMatchTextContent("Unavailable1 resource");
	await expect.poll(() => fake.requests(BuildService, "listBuilds").at(-1)?.resourceIds).toEqual(["res-0"]);
});

test("each Deployments widget opens on its own saved filter", async () => {
	const settings = (filter: DeploymentsFilter) => ({ case: "deployments", value: { filter, rows: 10 } }) as const;
	const fake = await open([
		widget("a", settings(DeploymentsFilter.RUNNING)),
		widget("f", settings(DeploymentsFilter.FAILED)),
	]);
	const pressed = () =>
		page
			.getByRole("group", { name: "Filter deployments by status" })
			.elements()
			.map((group) => group.querySelector('[aria-pressed="true"]')!.textContent.replace(/\d+$/, ""));
	await expect.poll(pressed).toEqual(["Running", "Failed"]);
	await expect
		.poll(() => fake.requests(DeploymentService, "listDeployments").map((r) => r.statuses))
		.toContainEqual([DeploymentStatus.RUNNING]);
	await page.getByRole("button", { name: /^All/ }).first().click();
	await expect.poll(pressed).toEqual(["All", "Failed"]);
});

test("a widget with its own range reads it and says so, and the header's range leaves with the last follower", async () => {
	const fake = await open([widget("r", { case: "requests", value: {} }, { columns: 3 })]);
	const header = page.getByRole("group", { name: "Time range" });
	await expect.element(header).toBeVisible();
	await button("Customize").click();
	await button("Requests time range: Dashboard range").click();
	await page.getByRole("menuitemradio", { name: "1h" }).click();
	await expect.element(header).not.toBeInTheDocument();
	await expect.poll(() => metrics(fake).map(spanSeconds)).toContain(3600);
	await expect.element(card("Requests")).toMatchTextContent("RangePast hour");
	await button("Save").click();
	await expect.poll(() => saved(fake)[0]!.rangeSeconds).toBe(3600);
});

test("a range longer than what is retained is cut to it", async () => {
	const fake = await open([widget("r", { case: "requests", value: {} }, { columns: 3, rangeSeconds: 2_592_000 })]);
	await expect.element(card("Requests")).toMatchTextContent("Past 7 days");
	await expect.poll(() => metrics(fake).map(spanSeconds)).toEqual([604_800]);
});

test("errors counts 4xx beside 5xx when asked", async () => {
	const fake = await open([
		widget("e", { case: "errors", value: { statuses: ErrorStatuses.CLIENT_AND_SERVER } }, { columns: 3 }),
	]);
	await expect.element(card("Errors")).toMatchTextContent("Counts4xx and 5xx");
	await expect
		.poll(() => metrics(fake).flatMap((r) => r.params!.attributeIn.map((a) => a.values)))
		.toContainEqual(["4", "5"]);
});

test("error events takes warnings and shows as many rows as set", async () => {
	const fake = api([widget("e", { case: "errorEvents", value: { rows: 3, includeWarnings: true } })]);
	const events = Array.from({ length: 6 }, (_, i) => ({
		id: `event-${i.toString()}`,
		type: "deployment.failed",
		severity: "error",
	}));
	fake.on(EventService, { listEvents: () => ({ events, totalCount: events.length }) });
	await setup("dashboard", desktop, fake);
	await expect
		.poll(() => fake.requests(EventService, "listEvents").at(-1)?.filter?.severities)
		.toEqual(["error", "warning"]);
	// The header row is one of them.
	const rows = () => section("Error events").getByRole("row").elements().length - 1;
	await expect.poll(rows).toBe(3);
	await button("Customize").click();
	await button("Error events settings").click();
	await button("Increase rows shown").click();
	await button("Close").click();
	await expect.poll(rows).toBe(4);
});

test("the service map leaves hidden resources off", async () => {
	await open([widget("m", { case: "serviceMap", value: { hiddenResourceIds: ["res-0"] } }, { columns: 12 })]);
	await expect.element(section("Service map")).toMatchTextContent(`Hidden${longName}`);
	const map = section("Service map").getByRole("region", { name: "Map" });
	await expect.element(map).toMatchTextContent(lastName);
	await expect.element(map).not.toMatchTextContent(longName);
});

test("widgets that read the same share one request", async () => {
	const tile = (id: string, rangeSeconds?: number) =>
		widget(id, { case: "requests", value: {} }, { columns: 3, ...(rangeSeconds && { rangeSeconds }) });
	const fake = await open([tile("a"), tile("b"), tile("c", 3600), tile("d", 3600)]);
	await expect.element(card("Requests").first()).toBeVisible();
	// The range and the one before it, for 24h and for 1h.
	await expect.poll(() => metrics(fake).length).toBe(4);
});

const rollouts = (id: string, filter: DeploymentsFilter) =>
	widget(id, { case: "deployments", value: { filter, rows: 10 } }, { columns: 12 });
const picked = (at: number) =>
	page
		.getByRole("group", { name: "Filter deployments by status" })
		.elements()
		.at(at)
		?.querySelector('[aria-pressed="true"]')
		?.textContent.replace(/\d+$/, "");
const pick = async (at: number, name: string) => {
	await page
		.getByRole("button", { name: new RegExp(`^${name}`) })
		.nth(at)
		.click();
};

test("each Deployments widget keeps its picked filter in the address", async () => {
	await open([rollouts("a", DeploymentsFilter.ALL), rollouts("b", DeploymentsFilter.FAILED)]);
	await expect.poll(() => [picked(0), picked(1)]).toEqual(["All", "Failed"]);
	await pick(0, "Running");
	await pick(1, "In progress");
	await expect.poll(() => new URLSearchParams(location.search).get("deploys")).toBe("running");
	await expect.poll(() => new URLSearchParams(location.search).get("deploys-b")).toBe("progress");
	await expect.poll(() => [picked(0), picked(1)]).toEqual(["Running", "In progress"]);
});

test("Back returns to the picked filter", async () => {
	const fake = api([rollouts("a", DeploymentsFilter.ALL)]);
	const { router } = await setup("dashboard", desktop, fake);
	await pick(0, "Failed");
	await section("Deployments").getByRole("link", { name: "View all" }).click();
	await expect.poll(() => router.state.location.pathname).toContain("/deployments");
	await router.navigate(-1);
	await expect.poll(() => picked(0)).toBe("Failed");
});

test("a saved filter changed in Customize shows over the picked one", async () => {
	const fake = api([rollouts("a", DeploymentsFilter.ALL)]);
	await setup("dashboard", desktop, fake, "?env=production&deploys=running");
	await expect.poll(() => picked(0)).toBe("Running");
	await button("Customize").click();
	await button("Deployments settings").click();
	await page.getByRole("group", { name: "Opens on" }).getByRole("button", { name: "Failed" }).click();
	await button("Close").click();
	await expect.poll(() => picked(0)).toBe("Failed");
});

test("with no range in the header, every tile with one of its own says it", async () => {
	const tile = (id: string, rangeSeconds: number) =>
		widget(id, { case: "requests", value: {} }, { columns: 3, rangeSeconds });
	await setup("dashboard", desktop, api([tile("d", 86_400), tile("w", 604_800)]), "?env=production&range=7d");
	await expect.element(card("Requests").first()).toMatchTextContent("RangePast 24 hours");
	await expect.element(card("Requests").nth(1)).toMatchTextContent("RangePast 7 days");
	await expect.element(page.getByRole("group", { name: "Time range" })).not.toBeInTheDocument();
});

test("retrying the tiles never asks for every resource on behalf of a tile with none left", async () => {
	const fake = api([
		widget("g", { case: "requests", value: { resourceIds: [GONE] } }, { columns: 3 }),
		widget("e", { case: "errors", value: { resourceIds: ["res-0"] } }, { columns: 3 }),
	]);
	fake.on(ObservabilityService, {
		queryMetrics: () => {
			throw new ConnectError("no telemetry", Code.Unavailable);
		},
	});
	await setup("dashboard", desktop, fake);
	await button("Retry").click();
	await expect.poll(() => metrics(fake).length).toBeGreaterThanOrEqual(4);
	expect(metrics(fake).filter((r) => r.scope?.resourceIds.join() !== "res-0")).toHaveLength(0);
});

test("a filter this version does not know opens on every status", async () => {
	const newer = rollouts("a", DeploymentsFilter.ALL);
	Object.assign(newer.settings.value!, { filter: 99 });
	await open([newer]);
	await expect.poll(() => picked(0)).toBe("All");
});

test("names already in the settings form stay while the changed list is read", async () => {
	const fake = api([widget("b", { case: "builds", value: { rows: 5, resourceIds: ["res-0", "res-1"] } })]);
	fake.on(ResourceService, {
		listWorkspaceResources: async (request) => {
			if (request.resourceIds.join() === "res-0") await new Promise(() => undefined);
			return { resources: request.resourceIds.length === 0 ? [] : resources };
		},
	});
	await setup("dashboard", desktop, fake);
	await button("Customize").click();
	await button("Builds settings").click();
	const list = page.getByRole("group", { name: "Resources", exact: true });
	await expect.element(list).toMatchTextContent(longName);
	await button(`Remove ${lastName}`).click();
	await expect.element(list).not.toMatchTextContent(lastName);
	await expect.element(list).toMatchTextContent(longName);
	await expect.element(list).not.toMatchTextContent("Loading");
});

test("chosen jobs without a schedule are said to have none", async () => {
	const fake = api([widget("j", { case: "jobs", value: { resourceIds: ["res-job"] } })]);
	const manual = create(ResourceSchema, {
		id: "res-job",
		name: "import",
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "" } } } }],
	});
	fake.on(ResourceService, { listWorkspaceResources: () => ({ resources: [manual] }) });
	await setup("dashboard", desktop, fake);
	await expect.element(section("Jobs")).toMatchTextContent("None of the chosen jobs has a schedule");
});

test("the rest of a narrowed tile's resources open Metrics on the same resources", async () => {
	const fake = api([widget("r", { case: "requests", value: { resourceIds: ["res-0", "res-1"] } }, { columns: 3 })]);
	fake.on(ObservabilityService, {
		queryMetrics: (request) => ({
			series: Array.from({ length: 7 }, (_, i) => ({
				resourceId: `res-${i.toString()}`,
				points: [{ timestamp: { seconds: request.params!.endTime!.seconds - 7200n }, value: 1 }],
			})),
		}),
	});
	await setup("dashboard", desktop, fake);
	await card("Requests").hover();
	const rest = card("Requests").getByRole("link", { name: /more/ });
	await expect.element(rest).toBeVisible();
	const href = new URL(rest.element().getAttribute("href")!, location.origin);
	expect(href.searchParams.get("q")).toBe(`(resource:${longName} OR resource:${lastName})`);
});

test("the map's hidden list offers resources of every environment", async () => {
	const fake = await open([widget("m", { case: "serviceMap", value: {} }, { columns: 12 })]);
	await button("Customize").click();
	await button("Service map settings").click();
	await page.getByRole("combobox", { name: "Add to hidden resources" }).fill("second");
	await expect
		.poll(() => fake.requests(ResourceService, "listWorkspaceResources").find((r) => r.query === "second"))
		.toMatchObject({ environmentScoped: false, environmentId: "" });
});

const parameter = () => new URLSearchParams(location.search).get("deploys");
const saveOpensOnFailed = async () => {
	await button("Customize").click();
	await button("Deployments settings").click();
	await page.getByRole("group", { name: "Opens on" }).getByRole("button", { name: "Failed" }).click();
	await button("Close").click();
};

test("Discard brings back the filter picked before Customize", async () => {
	const fake = api([rollouts("a", DeploymentsFilter.ALL)]);
	await setup("dashboard", desktop, fake, "?env=production&deploys=running");
	await saveOpensOnFailed();
	await expect.poll(parameter).toBeNull();
	await button("Discard").click();
	await expect.poll(() => picked(0)).toBe("Running");
	expect(parameter()).toBe("running");
});

test("Reset to default clears the picked filter", async () => {
	const fake = api([rollouts("a", DeploymentsFilter.FAILED)]);
	await setup("dashboard", desktop, fake, "?env=production&deploys=running");
	await button("Customize").click();
	await button("Reset to default").click();
	await button("Reset layout").click();
	await expect.element(button("Customize")).toBeVisible();
	await expect.poll(parameter).toBeNull();
});
