/// <reference types="@vitest/browser-playwright" />
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { TokenService } from "@gen/loco/token/v1/token_pb";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test } from "vitest";
import { cdp, page, userEvent } from "vitest/browser";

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

test("a failed read of the references keeps the boxes and can be retried", async () => {
	let fail = true;
	await openMap(
		mapApi().on(ResourceService, {
			listResourceOutputs: () => {
				if (fail) throw new ConnectError("database offline", Code.Internal);
				return reading("PUBLIC_URL");
			},
		}),
	);
	await expect.element(page.getByRole("alert").getByText("Couldn’t load the lines")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	await expect.element(page.getByText("No references yet.", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByText("References")).not.toBeInTheDocument();
	await expect.element(page.getByText("Reads variables from", { exact: true })).not.toBeInTheDocument();
	fail = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => lines("reference")).toBe(1);
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
});

test("the widget draws its boxes beside a failed read of the references", async () => {
	const api = mapApi().on(ResourceService, {
		listResourceOutputs: () => {
			throw new ConnectError("database offline", Code.Internal);
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(page.getByText("Couldn’t load the lines")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
});

test("a failed resource list is reported as that call", async () => {
	await openMap(
		mapApi().on(ResourceService, {
			listWorkspaceResources: () => {
				throw new ConnectError("database offline", Code.Internal);
			},
		}),
	);
	await expect.element(page.getByText("ResourceService/ListWorkspaceResources")).toBeVisible();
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
	// The widget takes half of a desktop dashboard.
	await page.viewport(2000, desktop[1]);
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

test("a box names the region a problem is limited to", async () => {
	const partial = service("web", ["us-ca-1", "eu-de-1"]);
	partial.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.DEGRADED,
				regions: [
					{ region: "us-ca-1", readyReplicas: 1, desiredReplicas: 1, status: ResourceStatus.HEALTHY },
					{ region: "eu-de-1", desiredReplicas: 1, status: ResourceStatus.DEGRADED },
				],
			},
		],
	}).environmentStatuses;
	await openMap(mapApi("PUBLIC_URL", [partial, API]));
	await expect.element(box("web").getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(box("web")).toHaveAccessibleDescription(/ in eu-de-1$/);
	await expect.element(box("api").getByText("us-ca-1")).not.toBeInTheDocument();
});

const scroller = () => page.getByRole("region", { name: "Map" }).element();

test("dragging from a box pans the map without opening it, and dragging in its details does not", async () => {
	await setup("map", [390, 844], chainApi());
	await expect.element(box("b")).toBeVisible();
	await userEvent.dragAndDrop(box("b"), box("a"));
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	const panned = scroller().scrollLeft;
	await box("b").click();
	const heading = page.getByRole("dialog").getByText("Downstream", { exact: true });
	await expect.element(heading).toBeInTheDocument();
	await userEvent.dragAndDrop(heading, heading, {
		sourcePosition: { x: 80, y: 5 },
		targetPosition: { x: 5, y: 5 },
	});
	expect(scroller().scrollLeft).toBe(panned);
});

test("a drag released outside the map is over", async () => {
	await setup("map", [390, 844], chainApi());
	const outside = page.getByRole("heading", { name: "Service map" });
	await box("a").click();
	await userEvent.keyboard("{Escape}");
	const map = page.getByRole("region", { name: "Map" });
	const across = { targetPosition: { x: 200, y: 300 } };
	await userEvent.dragAndDrop(outside, map, across);
	expect(scroller().scrollLeft).toBe(0);
	await userEvent.dragAndDrop(box("a"), outside, { targetPosition: { x: 2, y: 5 } });
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
	const panned = scroller().scrollLeft;
	await userEvent.dragAndDrop(outside, map, across);
	expect(scroller().scrollLeft).toBe(panned);
});

test("a press whose release never arrives neither follows the pointer nor doubles the next drag", async () => {
	await setup("map", [390, 844], chainApi());
	await expect.element(box("b")).toBeVisible();
	const map = scroller();
	const { left, top } = map.getBoundingClientRect();
	const at = (x: number, buttons: number) => ({
		pointerType: "mouse",
		button: 0,
		buttons,
		clientX: left + x,
		clientY: top + 200,
		bubbles: true,
	});
	const press = () => map.dispatchEvent(new PointerEvent("pointerdown", at(200, 1)));
	const move = (x: number, buttons: number) => window.dispatchEvent(new PointerEvent("pointermove", at(x, buttons)));
	press();
	move(100, 0);
	expect(map.scrollLeft).toBe(0);
	press();
	press();
	move(150, 1);
	expect(map.scrollLeft).toBe(50);
	window.dispatchEvent(new PointerEvent("pointerup", at(150, 0)));
});

test("Tab from an opened line closes it and moves on through the map", async () => {
	await openMap();
	await openLine(LINE);
	await expect.element(page.getByRole("dialog")).toBeVisible();
	await userEvent.tab();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	expect(document.activeElement).not.toBe(document.body);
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

/** Deployed in staging only, and configured in production, with everything a restart and a roll back need. */
function stagingOnly() {
	const resource = service("web", ["us-ca-1"]);
	resource.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [
			{
				environmentId: "env-2",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: "dep-s",
						servingDeploymentId: "dep-s",
						lastGoodDeploymentId: "dep-s",
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	}).environmentStatuses;
	const deployment = (id: string) =>
		create(DeploymentSchema, {
			id,
			resourceId: resource.id,
			environmentId: "env-2",
			status: DeploymentStatus.RUNNING,
			placements: [{ region: "us-ca-1", live: true }],
		});
	return mapApi("PUBLIC_URL", [resource])
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
					{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
				],
			}),
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [deployment("dep-s")] }),
			getDeployment: (request) => ({ deployment: deployment(request.deploymentId) }),
		});
}

test.each(["map", "resources"] as const)(
	"the %s row menu offers no restart or roll back for another environment",
	async (view) => {
		await setup(view, desktop, stagingOnly());
		if (view === "map") await box("web").click();
		const row = view === "map" ? page.getByRole("dialog") : page.getByRole("table", { name: "Services" });
		await row.getByRole("button", { name: "Actions for web", exact: true }).click();
		await expect.element(page.getByRole("menuitem", { name: /^Restart/ })).toHaveAttribute("aria-disabled", "true");
		// A roll back appears once its target has loaded, so the absence is read after the menu has settled.
		await new Promise((resolve) => setTimeout(resolve, 500));
		expect(page.getByRole("menuitem", { name: /^Roll back/ }).elements()).toHaveLength(0);
	},
);

test("a picked region that no box is in any more gives way to all regions", async () => {
	let resources = [WEB, API];
	const { queryClient } = await openMap(
		mapApi().on(ResourceService, { listWorkspaceResources: () => ({ resources }) }),
	);
	await page.getByRole("button", { name: "eu-de-1", exact: true }).click();
	await expect.element(page.getByText("1 of 2", { exact: true })).toBeVisible();
	resources = [service("web", ["us-ca-1"]), service("api", ["ap-south-1"])];
	await queryClient.refetchQueries();
	await expect.element(page.getByRole("button", { name: "All regions" })).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByText("1 of 2", { exact: true })).not.toBeInTheDocument();
});

test("the widget says there is more to the right once its map grows", async () => {
	const links = (slugs: string[]) => ({
		resources: slugs.slice(1).map((slug, i) => ({ resourceSlug: slug, usedBy: [{ resourceSlug: slugs[i]! }] })),
	});
	let slugs = chain.slice(0, 2);
	const api = mapApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources: slugs.map((slug) => service(slug, ["us-ca-1"])) }),
		listResourceOutputs: () => links(slugs),
	});
	const { queryClient } = await setup("dashboard", [390, 844], api);
	const more = page.getByRole("img", { name: "More of the map to the right" });
	await expect.element(box("b")).toBeVisible();
	await expect.element(more).not.toBeInTheDocument();
	slugs = chain;
	await queryClient.refetchQueries();
	await expect.element(more).toBeVisible();
});

test("a degraded job is flagged on its pill in the widget", async () => {
	const job = create(ResourceSchema, {
		id: "res-nightly",
		workspaceId: "wks-1",
		slug: "nightly",
		name: "nightly",
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "@daily" } } } }],
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.DEGRADED }],
	});
	await setup("dashboard", desktop, mapApi("PUBLIC_URL", [job, API]));
	await expect.element(page.getByRole("button", { name: /^nightly, / }).getByText("Degraded")).toBeInTheDocument();
});

test.each([30, 31])("the widget asks for one page of %i resources and draws at most 30", async (count) => {
	const resources = Array.from({ length: count }, (_, i) => service(`r${String(i)}`, ["us-ca-1"]));
	const api = mapApi().on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: resources.slice(0, request.pageSize || count),
			totalCount: count,
		}),
		listResourceOutputs: () => ({}),
	});
	await setup("dashboard", desktop, api);
	const map = page.getByRole("button", { name: "r0, Service", exact: true });
	if (count > 30) await expect.element(page.getByText("31 resources", { exact: true })).toBeVisible();
	else await expect.element(map).toBeVisible();
	expect(api.requests(ResourceService, "listWorkspaceResources")).toContainEqual(
		expect.objectContaining({ pageSize: 30, includeTotalCount: true }),
	);
	expect(api.requests(ResourceService, "listResourceOutputs")).toHaveLength(count > 30 ? 0 : 1);
	expect(map.elements()).toHaveLength(count > 30 ? 0 : 1);
});

test("Fit zooms out until the whole map is in view", async () => {
	await setup("map", [390, 844], chainApi());
	await expect.element(page.getByText("81%", { exact: true })).toBeVisible();
	expect(scroller().scrollWidth).toBeGreaterThan(scroller().clientWidth);
	await page.getByRole("button", { name: "Fit to view" }).click();
	await expect.poll(() => scroller().scrollWidth - scroller().clientWidth).toBeLessThanOrEqual(1);
	await expect.element(page.getByText("81%", { exact: true })).not.toBeInTheDocument();
});

/** Whether the element is inside the map's frame. */
function inFrame(element: Element) {
	const [frame, rect] = [scroller().getBoundingClientRect(), element.getBoundingClientRect()];
	return rect.left >= frame.left - 1 && rect.right <= frame.right + 1;
}

test.each(["map", "dashboard"] as const)("focusing a box out of view on the %s brings it into view", async (view) => {
	await setup(view, [390, 844], chainApi());
	await expect.element(box("d")).toBeInTheDocument();
	expect(inFrame(box("d").element())).toBe(false);
	(box("d").element() as HTMLElement).focus();
	await expect.poll(() => inFrame(box("d").element())).toBe(true);
});

test("a map too wide to read opens on its first problem", async () => {
	const resources = chain.map((slug) => service(slug, ["us-ca-1"]));
	resources[3]!.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.DEGRADED }],
	}).environmentStatuses;
	await setup("map", [390, 844], chainApi().on(ResourceService, { listWorkspaceResources: () => ({ resources }) }));
	await expect.element(box("d")).toBeInTheDocument();
	await expect.poll(() => inFrame(box("d").element())).toBe(true);
});

test("the widget opened on a problem says there is more to the left", async () => {
	const resources = chain.map((slug) => service(slug, ["us-ca-1"]));
	resources[3]!.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.DEGRADED }],
	}).environmentStatuses;
	await setup(
		"dashboard",
		[390, 844],
		chainApi().on(ResourceService, { listWorkspaceResources: () => ({ resources }) }),
	);
	await expect.element(page.getByRole("img", { name: "More of the map to the left" })).toBeVisible();
});

/** A finger drawn from a point of the element, as a touch screen reports it. */
async function swipe(element: Element, x: number, y: number) {
	const from = element.getBoundingClientRect();
	// The test page sits, scaled, in a frame of the runner's page, which is what the browser is driven in.
	const frame = window.frameElement!.getBoundingClientRect();
	const scale = frame.width / window.innerWidth;
	await cdp().send("Input.synthesizeScrollGesture", {
		x: frame.left + (from.left + from.width / 2) * scale,
		y: frame.top + (from.top + from.height / 2) * scale,
		xDistance: x * scale,
		yDistance: y * scale,
		gestureSourceType: "touch",
	});
}

async function touchScreen() {
	await cdp().send("Emulation.setTouchEmulationEnabled", { enabled: true });
	onTestFinished(async () => {
		await cdp().send("Emulation.setTouchEmulationEnabled", { enabled: false });
	});
	expect(matchMedia("(pointer: coarse)").matches).toBe(true);
}

test("a finger drags the map on a phone", async () => {
	await touchScreen();
	await setup("map", [390, 844], chainApi());
	await expect.element(box("b")).toBeVisible();
	await swipe(scroller(), -150, 0);
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
});

test("on a phone the widget takes a sideways swipe and leaves an upward one to the dashboard", async () => {
	await touchScreen();
	await setup("dashboard", [390, 500], chainApi());
	await expect.element(box("b")).toBeInTheDocument();
	scroller().scrollIntoView({ block: "center" });
	const widgetTop = () => scroller().getBoundingClientRect().top;
	const before = widgetTop();
	await swipe(scroller(), 0, -150);
	await expect.poll(widgetTop).toBeLessThan(before);
	expect(scroller().scrollTop).toBe(0);
	scroller().scrollIntoView({ block: "center" });
	await swipe(scroller(), -150, 0);
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
});
