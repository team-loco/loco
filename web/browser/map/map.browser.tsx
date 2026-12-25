import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { TokenService } from "@gen/loco/token/v1/token_pb";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { base, dashboardApi, desktop, setup } from "../dashboard/dashboard-fixture";

const service = (slug: string, regions: string[]) =>
	create(ResourceSchema, {
		id: `res-${slug}`,
		workspaceId: "wks-1",
		slug,
		name: slug,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: { regions: Object.fromEntries(regions.map((region) => [region, { enabled: true }])) },
					},
				},
			},
		],
	});

const WEB = service("web", ["us-ca-1", "eu-de-1"]);
const API = service("api", ["us-ca-1"]);
const LINE = "web reads variables from api";

const reading = (key: string) => ({
	resources: [
		{ resourceSlug: "api", usedBy: [{ resourceSlug: "web", references: [{ variable: "API_URL", key }] }] },
		{ resourceSlug: "web" },
	],
});

function mapApi(key = "PUBLIC_URL", resources = [WEB, API]) {
	return dashboardApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources }),
		listResourceOutputs: () => reading(key),
	});
}

const openMap = async (api = mapApi()) => await setup("map", desktop, api);

const box = (name: string) => page.getByRole("button", { name: `${name}, Service`, exact: true });
const lines = (kind: string) => document.querySelectorAll(`[data-line="${kind}"]`).length;

/** A level line has no height to point at, so the keyboard opens it. */
async function openLine(name: string | RegExp) {
	const line = page.getByRole("button", { name });
	await expect.element(line).toBeInTheDocument();
	(line.element() as SVGElement).focus();
	await userEvent.keyboard("{Enter}");
}

test("a box opens its connections with the variables that read them", async () => {
	const { api } = await openMap();
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	await box("web").click();
	const downstream = page.getByRole("region", { name: "Downstream" });
	await expect.element(downstream.getByRole("button", { name: "api" })).toBeVisible();
	await expect.element(downstream.getByRole("listitem")).toHaveTextContent("API_URL reads PUBLIC_URL");
	await downstream.getByRole("button", { name: "api" }).click();
	const upstream = page.getByRole("region", { name: "Upstream" });
	await expect.element(upstream.getByRole("button", { name: "web" })).toBeVisible();
	expect(api.requests(ResourceService, "getResourceEnv")).toHaveLength(0);
});

test("a private address the caller's region cannot reach is flagged", async () => {
	await openMap(mapApi("PRIVATE_URL"));
	await expect.poll(() => lines("unresolved")).toBe(1);
	await expect.element(page.getByText("Can’t resolve in a region", { exact: true })).toBeVisible();
	await openLine(`${LINE}, can’t resolve in eu-de-1`);
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(details.getByRole("listitem")).toHaveTextContent("API_URL reads PRIVATE_URL");
});

test("filtering and picking a region count the matching resources", async () => {
	await openMap();
	const filter = page.getByRole("textbox", { name: "Filter resources" });
	const count = page.getByText("1 of 2", { exact: true });
	await filter.fill("web");
	await expect.element(count).toBeVisible();
	await filter.fill("");
	await expect.element(count).not.toBeInTheDocument();
	await page.getByRole("button", { name: "eu-de-1", exact: true }).click();
	await expect.element(count).toBeVisible();
});

test("resources with no references are drawn with how to make one", async () => {
	await openMap(mapApi().on(ResourceService, { listResourceOutputs: () => ({}) }));
	await expect.element(box("api")).toBeVisible();
	await expect.element(page.getByText("No references yet.", { exact: false })).toBeVisible();
	expect(lines("reference")).toBe(0);
});

test("an environment with no resources says so", async () => {
	await openMap(mapApi("PUBLIC_URL", []));
	await expect.element(page.getByText("No resources in", { exact: false })).toBeVisible();
});

test("a failed read of the references can be retried", async () => {
	let fail = true;
	await openMap(
		mapApi().on(ResourceService, {
			listResourceOutputs: () => {
				if (fail) throw new ConnectError("database offline", Code.Internal);
				return reading("PUBLIC_URL");
			},
		}),
	);
	const retry = page.getByRole("button", { name: "Retry", exact: true });
	await expect.element(retry).toBeVisible();
	fail = false;
	await retry.click();
	await expect.element(box("web")).toBeVisible();
});

test("the dashboard widget draws the map and links to it", async () => {
	await setup("dashboard", desktop, mapApi());
	await expect.element(page.getByRole("heading", { name: "Service map" })).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	await expect
		.element(page.getByRole("link", { name: "Open map" }))
		.toHaveAttribute("href", `${base}/map?env=production`);
});

test("a map wider than its widget says there is more to the right", async () => {
	const chain = ["a", "b", "c", "d"];
	const api = mapApi(
		"PUBLIC_URL",
		chain.map((slug) => service(slug, ["us-ca-1"])),
	).on(ResourceService, {
		listResourceOutputs: () => ({
			resources: chain.slice(1).map((slug, i) => ({ resourceSlug: slug, usedBy: [{ resourceSlug: chain[i]! }] })),
		}),
	});
	await setup("dashboard", [390, 844], api);
	const more = page.getByRole("img", { name: "More of the map to the right" });
	await expect.element(more).toBeVisible();
	await page.viewport(desktop[0], desktop[1]);
	await expect.element(more).not.toBeInTheDocument();
});

const chain = ["a", "b", "c", "d"];
const chainApi = () =>
	mapApi(
		"PUBLIC_URL",
		chain.map((slug) => service(slug, ["us-ca-1"])),
	).on(ResourceService, {
		listResourceOutputs: () => ({
			resources: chain.slice(1).map((slug, i) => ({ resourceSlug: slug, usedBy: [{ resourceSlug: chain[i]! }] })),
		}),
	});

test("a failed update shows on the map and flags the box in the widget", async () => {
	const failed = service("web", ["us-ca-1"]);
	const [status] = create(ResourceSchema, {
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: [{ region: "us-ca-1", readyReplicas: 1, placementStatus: PlacementStatus.FAILED }],
			},
		],
	}).environmentStatuses;
	failed.environmentStatuses = [status!];
	const api = mapApi("PUBLIC_URL", [failed, API]);
	const view = await openMap(api);
	await expect.element(box("web").getByText("Update failed")).toBeInTheDocument();
	await view.unmount();
	await setup("dashboard", desktop, mapApi("PUBLIC_URL", [failed, API]));
	await expect.element(box("web").getByText("Update failed")).toBeInTheDocument();
	await expect.element(box("api").getByText("Update failed")).not.toBeInTheDocument();
});

test("dragging from a box pans the map without opening it, and dragging in its details does not", async () => {
	await setup("map", [390, 844], chainApi());
	const map = page.getByRole("region", { name: "Map" });
	await expect.element(box("b")).toBeVisible();
	await userEvent.dragAndDrop(box("b"), box("a"));
	await expect.poll(() => map.element().scrollLeft).toBeGreaterThan(0);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	const panned = map.element().scrollLeft;
	await box("b").click();
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("Downstream", { exact: true })).toBeInTheDocument();
	await userEvent.dragAndDrop(details.getByText("Downstream", { exact: true }), details.getByText("Upstream"));
	expect(map.element().scrollLeft).toBe(panned);
});

test("a workspace with more resources than the widget draws shows only their number", async () => {
	const api = mapApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources: [WEB, API], totalCount: 31 }),
	});
	await setup("dashboard", desktop, api);
	await expect.element(page.getByText("31 resources", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("link", { name: "Open map" })).toBeVisible();
	expect(box("web").elements()).toHaveLength(0);
	expect(api.requests(ResourceService, "listResourceOutputs")).toHaveLength(0);
});

test("without read on the workspace nothing claims there are no references", async () => {
	const api = mapApi().on(TokenService, {
		getScopes: () => ({
			scopes: [{ entityType: EntityType.RESOURCE, entityId: WEB.id, scope: Scope.READ }],
		}),
	});
	await openMap(api);
	await expect.element(page.getByText("Lines need read access", { exact: false })).toBeVisible();
	await expect.element(page.getByText("References")).not.toBeInTheDocument();
	await box("web").click();
	await expect.element(page.getByRole("dialog").getByText("Status", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Upstream")).not.toBeInTheDocument();
	await expect.element(page.getByText("Downstream")).not.toBeInTheDocument();
});

test("a resource is deleted from the row menu of its box", async () => {
	const api = mapApi().on(ResourceService, { deleteResource: () => ({}) });
	await openMap(api);
	await box("web").click();
	await page.getByRole("button", { name: "Actions for web", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog", { name: "Delete web?" });
	await dialog.getByRole("textbox").fill("web");
	await dialog.getByRole("button", { name: "Delete", exact: true }).click();
	await expect.poll(() => api.requests(ResourceService, "deleteResource")).toHaveLength(1);
});

test("a job's box shows the outcome of its newest run", async () => {
	const job = create(ResourceSchema, {
		id: "res-nightly",
		workspaceId: "wks-1",
		slug: "nightly",
		name: "nightly",
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "@daily" } } } }],
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.HEALTHY }],
	});
	const api = mapApi("PUBLIC_URL", [job, API]).on(ResourceService, {
		queryJobActivity: () => ({
			jobs: [{ resourceId: job.id, lastFinishedRun: { outcome: JobRunOutcome.FAILED } }],
		}),
	});
	await openMap(api);
	await expect.element(page.getByRole("button", { name: /^nightly, / }).getByText("Failing")).toBeInTheDocument();
});
