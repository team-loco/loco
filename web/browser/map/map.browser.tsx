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
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { layoutMap } from "@/pages/map/layout";

import { base, desktop, setup } from "../dashboard/dashboard-fixture";
import {
	API,
	VARIABLES,
	WEB,
	asReader,
	box,
	chain,
	chainApi,
	inTurn,
	lines,
	mapApi,
	openMap,
	reading,
	scroller,
	service,
	swipe,
	touchScreen,
} from "./map-fixture";

vi.mock("@/pages/map/layout", { spy: true });

const LINE = "web reads variables from api";

/** A level line has no height to point at, so the keyboard opens it. */
async function openLine(name: string | RegExp) {
	const line = page.getByRole("button", { name });
	await expect.element(line).toBeInTheDocument();
	(line.element() as SVGElement).focus();
	await userEvent.keyboard("{Enter}");
}

/** Opens the region filter and checks each region in turn, then closes it. */
async function pickRegions(...names: string[]) {
	await page.getByRole("button", { name: /^(all regions|\d+ regions|[a-z]+-[a-z]+-\d+)$/i }).click();
	for (const name of names) await page.getByRole("option", { name, exact: true }).click();
	await userEvent.keyboard("{Escape}");
}

test("a box names its connections, and the line between them lists the variables", async () => {
	const { api } = await openMap();
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	await box("web").click();
	const readsFrom = page.getByRole("region", { name: "Reads from" });
	await expect.element(readsFrom.getByRole("button", { name: "api" })).toBeVisible();
	await expect.element(readsFrom).not.toHaveTextContent("API_URL");
	await readsFrom.getByRole("button", { name: "api" }).click();
	const readBy = page.getByRole("region", { name: "Read by" });
	await expect.element(readBy.getByRole("button", { name: "web" })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await openLine(LINE);
	await expect.element(page.getByRole("dialog").getByRole("listitem")).toHaveTextContent("API_URL reads PUBLIC_URL");
	expect(api.requests(ResourceService, "getResourceEnv")).toHaveLength(0);
});

test("a variable named like the output it reads is listed once", async () => {
	await openMap(mapApi("API_URL"));
	await openLine(LINE);
	const variable = page.getByRole("dialog").getByRole("listitem");
	await expect.element(variable).toHaveTextContent("API_URL");
	await expect.element(variable).not.toHaveTextContent("reads");
});

test("a private address the caller's region cannot reach is flagged", async () => {
	await openMap(mapApi("PRIVATE_URL"));
	await expect.poll(() => lines("unresolved")).toBe(1);
	await expect.element(page.getByText("Can’t resolve in a region", { exact: true })).toBeVisible();
	await openLine(`${LINE}, can’t resolve in eu-de-1`);
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(details.getByRole("listitem")).toHaveTextContent("API_URL reads PRIVATE_URL");
	await userEvent.keyboard("{Escape}");
	await box("web").click();
	const readsFrom = page.getByRole("region", { name: "Reads from" });
	await expect.element(readsFrom.getByText("eu-de-1", { exact: true })).toBeVisible();
});

test("filtering and picking a region count the matching resources", async () => {
	await openMap();
	const filter = page.getByRole("textbox", { name: "Filter resources" });
	const count = page.getByText("1 of 2", { exact: true });
	await filter.fill("web");
	await expect.element(count).toBeVisible();
	await filter.fill("");
	await expect.element(count).not.toBeInTheDocument();
	await pickRegions("eu-de-1");
	await expect.element(count).toBeVisible();
});

test("picking two regions counts the boxes in either and clearing counts them all", async () => {
	const resources = [service("web", ["us-ca-1"]), service("api", ["eu-de-1"]), service("worker", ["ap-south-1"])];
	await openMap(mapApi("PUBLIC_URL", resources));
	await pickRegions("us-ca-1", "eu-de-1");
	await expect.element(page.getByRole("button", { name: "2 regions" })).toBeVisible();
	await expect.element(page.getByText("2 of 3", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "2 regions" }).click();
	await page.getByRole("button", { name: "Clear regions" }).click();
	await expect.element(page.getByText("2 of 3", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "All regions" })).toBeVisible();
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

test("the map shows the lines banner only in the variables mode", async () => {
	const api = mapApi().on(ResourceService, {
		listResourceOutputs: () => {
			throw new ConnectError("database offline", Code.Internal);
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(page.getByText("Couldn’t load the lines")).toBeVisible();
	await page.getByRole("group", { name: "Lines" }).getByRole("button", { name: "Traffic", exact: true }).click();
	await expect.element(page.getByRole("button", { name: /^web, / })).toBeVisible();
	await expect.element(page.getByText("Couldn’t load the lines")).not.toBeInTheDocument();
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

test.each(["map", "dashboard"] as const)("the %s keeps its banner while a retry is in flight", async (view) => {
	const answer = Promise.withResolvers<void>();
	let reads = 0;
	await setup(
		view,
		desktop,
		mapApi().on(ResourceService, {
			listResourceOutputs: async () => {
				if (reads++ === 0) throw new ConnectError("database offline", Code.Internal);
				await answer.promise;
				return reading("PUBLIC_URL");
			},
		}),
		VARIABLES,
	);
	const banner = page.getByRole("alert");
	await expect.element(banner.getByText("Couldn’t load the lines")).toBeVisible();
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(banner.getByRole("button", { name: /Retrying/ })).toHaveFocus();
	await expect.element(banner.getByText("Couldn’t load the lines")).toBeVisible();
	answer.resolve();
	await expect.element(banner).not.toBeInTheDocument();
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
	await expect.element(box("web")).not.toHaveAttribute("aria-describedby");
	await expect
		.element(page.getByRole("link", { name: "Open map" }))
		.toHaveAttribute("href", `${base}/map?env=production`);
});

test("the resources page links to the map of its environment", async () => {
	await setup("resources", desktop, mapApi());
	await expect
		.element(page.getByRole("link", { name: "Open map" }))
		.toHaveAttribute("href", `${base}/map?env=production`);
});

/** The chain paused at its first box and failing at its last, which opens out of view on a phone. */
function degradedChain() {
	const resources = chain.map((slug) => service(slug, ["us-ca-1"]));
	resources[0]!.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.PAUSED }],
	}).environmentStatuses;
	resources[3]!.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.DEGRADED }],
	}).environmentStatuses;
	return chainApi(resources);
}

const nightly = (status: ResourceStatus) =>
	create(ResourceSchema, {
		id: "res-nightly",
		workspaceId: "wks-1",
		slug: "nightly",
		name: "nightly",
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule: "@daily" } } } }],
		environmentStatuses: [{ environmentId: "env-1", status }],
	});

/** Scrolls the dashboard to its map widget, which draws its map once on screen. */
async function showWidget() {
	const heading = page.getByRole("heading", { name: "Service map" });
	await expect.element(heading).toBeInTheDocument();
	heading.element().scrollIntoView();
}

test("a map wider than its widget says there is more to the right", async () => {
	await setup("dashboard", [390, 844], chainApi());
	await showWidget();
	const more = page.getByRole("img", { name: "More of the map to the right" });
	await expect.element(more).toBeVisible();
	// The widget takes half of a desktop dashboard.
	await page.viewport(2000, desktop[1]);
	await expect.element(more).not.toBeInTheDocument();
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

test("a reader dragging from a box pans the map without opening it, and dragging in its details does not", async () => {
	await setup("map", [390, 844], asReader(chainApi()), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	await userEvent.dragAndDrop(box("b"), box("a"));
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
	expect(page.getByRole("dialog").elements()).toHaveLength(0);
	const panned = scroller().scrollLeft;
	await box("b").click();
	const heading = page.getByRole("dialog").getByText("Reads from", { exact: true });
	await expect.element(heading).toBeInTheDocument();
	await userEvent.dragAndDrop(heading, heading, {
		sourcePosition: { x: 40, y: 5 },
		targetPosition: { x: 5, y: 5 },
	});
	expect(scroller().scrollLeft).toBe(panned);
});

test("a drag released outside the map is over", async () => {
	await setup("map", [390, 844], asReader(chainApi()), VARIABLES);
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
	await setup("map", [390, 844], chainApi(), VARIABLES);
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
	await expect.element(page.getByRole("dialog").getByRole("link", { name: "Open web" })).toBeVisible();
	await expect.element(page.getByText("Read by")).not.toBeInTheDocument();
	await expect.element(page.getByText("Reads from")).not.toBeInTheDocument();
});

test("a resource is deleted from the row menu of its box, which closes its details", async () => {
	let resources = [WEB, API];
	const api = mapApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources }),
		deleteResource: () => {
			resources = [API];
			return {};
		},
	});
	await openMap(api);
	await box("web").click();
	await page.getByRole("button", { name: "Actions for web", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog", { name: "Delete web?" });
	await dialog.getByRole("textbox").fill("web");
	await dialog.getByRole("button", { name: "Delete", exact: true }).click();
	await expect.poll(() => api.requests(ResourceService, "deleteResource")).toHaveLength(1);
	await expect.element(box("web")).not.toBeInTheDocument();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	await expect.element(box("api")).not.toHaveClass("opacity-30");
});

test("a box that goes away while pointed at leaves the others lit", async () => {
	let resources = [WEB, API];
	const { queryClient } = await openMap(
		mapApi().on(ResourceService, {
			listWorkspaceResources: () => ({ resources }),
			listResourceOutputs: () => ({}),
		}),
	);
	await box("web").hover();
	await expect.element(box("api")).toHaveClass("opacity-30");
	resources = [API];
	await queryClient.refetchQueries();
	await expect.element(box("web")).not.toBeInTheDocument();
	await expect.element(box("api")).not.toHaveClass("opacity-30");
});

test("a job's box shows the outcome of its newest run", async () => {
	const job = nightly(ResourceStatus.HEALTHY);
	const api = mapApi("PUBLIC_URL", [job, API]).on(ResourceService, {
		queryJobActivity: () => ({
			jobs: [{ resourceId: job.id, lastFinishedRun: { outcome: JobRunOutcome.FAILED } }],
		}),
	});
	await openMap(api);
	await expect.element(page.getByRole("button", { name: /^nightly, / }).getByText("Failing")).toBeInTheDocument();
});

test.each(["map", "dashboard"] as const)("the %s says a job's runs could not be read", async (view) => {
	const job = nightly(ResourceStatus.HEALTHY);
	let fail = true;
	await setup(
		view,
		desktop,
		mapApi("PUBLIC_URL", [job, API]).on(ResourceService, {
			queryJobActivity: () => {
				if (fail) throw new ConnectError("database offline", Code.Internal);
				return { jobs: [{ resourceId: job.id, lastFinishedRun: { outcome: JobRunOutcome.FAILED } }] };
			},
		}),
	);
	// The dashboard's other widgets report the same call their own way.
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load job runs" });
	await expect.element(banner).toBeVisible();
	fail = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(banner).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: /^nightly, / }).getByText("Failing")).toBeInTheDocument();
});

test.each(["map", "dashboard"] as const)("the %s shows one banner when several reads fail", async (view) => {
	const job = nightly(ResourceStatus.HEALTHY);
	let fail = true;
	await setup(
		view,
		desktop,
		mapApi("PUBLIC_URL", [job, API])
			.on(EnvironmentService, {
				listServiceMapBoxes: () => {
					if (fail) throw new ConnectError("database offline", Code.Internal);
					return { boxes: [] };
				},
			})
			.on(ResourceService, {
				listResourceOutputs: () => {
					if (fail) throw new ConnectError("database offline", Code.Internal);
					return reading("PUBLIC_URL");
				},
				queryJobActivity: () => {
					if (fail) throw new ConnectError("database offline", Code.Internal);
					return { jobs: [] };
				},
			}),
	);
	const banner = page.getByRole("alert").filter({ hasText: /^Couldn’t load the saved layout/ });
	await expect.element(banner).toHaveLength(1);
	await expect.element(banner).toMatchTextContent("Couldn’t load the saved layout, job runs, and the lines");
	await expect.element(banner).not.toMatchTextContent("database offline");
	await expect.element(page.getByRole("button", { name: /^nightly, / })).toBeVisible();
	fail = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(banner).not.toBeInTheDocument();
});

test.each(["map", "dashboard"] as const)("the %s offers a retry when the map can't be drawn", async (view) => {
	onTestFinished(() => {
		vi.mocked(layoutMap).mockReset();
	});
	vi.mocked(layoutMap).mockImplementation(() => {
		throw new Error("chunk unavailable");
	});
	await setup(view, desktop, mapApi());
	const banner = page.getByRole("alert");
	await expect.element(banner.getByText("Couldn’t draw the map")).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Service map" })).toBeVisible();
	vi.mocked(layoutMap).mockReset();
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(box("web")).toBeVisible();
	await expect.element(banner).not.toBeInTheDocument();
});

/** A dozen services reading one, the last of them degraded: taller than the widget. */
function tallApi() {
	const readers = Array.from({ length: 12 }, (_, i) => service(`s${String(i)}`, ["us-ca-1"]));
	readers[11]!.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [{ environmentId: "env-1", status: ResourceStatus.DEGRADED }],
	}).environmentStatuses;
	return mapApi("PUBLIC_URL", [API, ...readers]).on(ResourceService, {
		listResourceOutputs: () => ({
			resources: [{ resourceSlug: "api", usedBy: readers.map(({ slug }) => ({ resourceSlug: slug })) }],
		}),
	});
}

const above = () => page.getByRole("img", { name: "More of the map above" });
const below = () => page.getByRole("img", { name: "More of the map below" });

test("a map taller than its widget says which way there is more", async () => {
	await setup("dashboard", desktop, tallApi());
	// It opens on the degraded box at the bottom.
	await expect.element(above()).toBeVisible();
	await expect.element(below()).not.toBeInTheDocument();
	scroller().scrollTo(0, 0);
	await expect.element(below()).toBeVisible();
	await expect.element(above()).not.toBeInTheDocument();
});

test("on a touch screen the widget opens at the top, with what it cuts off below", async () => {
	await touchScreen();
	await setup("dashboard", [390, 844], tallApi());
	await showWidget();
	await expect.element(below()).toBeVisible();
	expect(scroller().scrollTop).toBe(0);
});

/** Past the effects and query notices of the last render. */
const rendered = async () => await new Promise((resolve) => requestAnimationFrame(() => setTimeout(resolve)));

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
		const { queryClient } = await setup(view, desktop, stagingOnly());
		if (view === "map") await box("web").click();
		const row = view === "map" ? page.getByRole("dialog") : page.getByRole("table", { name: "Services" });
		await row.getByRole("button", { name: "Actions for web", exact: true }).click();
		await expect.element(page.getByRole("menuitem", { name: /^Restart/ })).toHaveAttribute("aria-disabled", "true");
		// A roll back appears once its target has been answered: the menu's requests are sent, answered and drawn
		// before the absence is read.
		await rendered();
		await expect.poll(() => queryClient.isFetching()).toBe(0);
		await rendered();
		expect(page.getByRole("menuitem", { name: /^Roll back/ }).elements()).toHaveLength(0);
	},
);

test("a picked region that no box is in any more drops out, and the last region leaves the map showing everything", async () => {
	let resources = [WEB, API];
	const { queryClient } = await openMap(
		mapApi().on(ResourceService, { listWorkspaceResources: () => ({ resources }) }),
	);
	await pickRegions("eu-de-1");
	await expect.element(page.getByText("1 of 2", { exact: true })).toBeVisible();
	resources = [service("web", ["us-ca-1"]), service("api", ["ap-south-1"])];
	await queryClient.refetchQueries();
	await expect.element(page.getByRole("button", { name: "All regions" })).toBeVisible();
	await expect.element(page.getByText("1 of 2", { exact: true })).not.toBeInTheDocument();
});

test("a pick that loses one of two regions leaves the other picked; one region left shows everything", async () => {
	let resources = [service("web", ["us-ca-1"]), service("api", ["eu-de-1"]), service("worker", ["ap-south-1"])];
	const { queryClient } = await openMap(
		mapApi("PUBLIC_URL", resources).on(ResourceService, { listWorkspaceResources: () => ({ resources }) }),
	);
	await pickRegions("us-ca-1", "eu-de-1");
	await expect.element(page.getByText("2 of 3", { exact: true })).toBeVisible();
	resources = [service("web", ["us-ca-1"]), service("worker", ["ap-south-1"])];
	await queryClient.refetchQueries();
	await expect.element(page.getByRole("button", { name: "us-ca-1", exact: true })).toBeVisible();
	await expect.element(page.getByText("1 of 2", { exact: true })).toBeVisible();
	resources = [service("web", ["us-ca-1"])];
	await queryClient.refetchQueries();
	await expect.element(page.getByText("1 of 1", { exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: /regions?$/i })).not.toBeInTheDocument();
});

test("the widget says there is more to the right once its map grows", async () => {
	let slugs = chain.slice(0, 2);
	const api = mapApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources: slugs.map((slug) => service(slug, ["us-ca-1"])) }),
		listResourceOutputs: () => inTurn(slugs),
	});
	const { queryClient } = await setup("dashboard", [390, 844], api);
	await showWidget();
	const more = page.getByRole("img", { name: "More of the map to the right" });
	await expect.element(box("b")).toBeVisible();
	await expect.element(more).not.toBeInTheDocument();
	slugs = chain;
	await queryClient.refetchQueries();
	await expect.element(more).toBeVisible();
});

test("a degraded job is flagged on its pill in the widget", async () => {
	await setup("dashboard", desktop, mapApi("PUBLIC_URL", [nightly(ResourceStatus.DEGRADED), API]));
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
	await expect.element(page.getByRole("link", { name: "Open map" })).toBeVisible();
	expect(api.requests(ResourceService, "listWorkspaceResources")).toContainEqual(
		expect.objectContaining({ pageSize: 30, includeTotalCount: true }),
	);
	const reads = api.requests(ResourceService, "listResourceOutputs");
	expect(reads).toEqual(count > 30 ? [] : [expect.objectContaining({ referencesOnly: true })]);
	expect(map.elements()).toHaveLength(count > 30 ? 0 : 1);
});

test("Fit zooms out until the whole map is in view", async () => {
	await setup("map", [390, 844], chainApi(), VARIABLES);
	await expect.element(page.getByText("81%", { exact: true })).toBeVisible();
	expect(scroller().scrollWidth).toBeGreaterThan(scroller().clientWidth);
	await page.getByRole("button", { name: "Fit to view" }).click();
	await expect.poll(() => scroller().scrollWidth - scroller().clientWidth).toBeLessThanOrEqual(1);
	await expect.element(page.getByText("81%", { exact: true })).not.toBeInTheDocument();
});

test("a map a little wider than its frame opens whole", async () => {
	const slugs = ["a", "b", "c", "d", "e"];
	const api = mapApi(
		"PUBLIC_URL",
		slugs.map((slug) => service(slug, ["us-ca-1"])),
	).on(ResourceService, { listResourceOutputs: () => inTurn(slugs) });
	await setup("map", desktop, api, VARIABLES);
	await expect.element(box("e")).toBeInTheDocument();
	await expect.poll(() => inFrame(box("e").element()) && inFrame(box("a").element())).toBe(true);
	expect(scroller().scrollWidth).toBeLessThanOrEqual(scroller().clientWidth);
	await expect.element(page.getByText("81%", { exact: true })).not.toBeInTheDocument();
});

test("the widget draws its map once it is on screen", async () => {
	const { queryClient } = await setup("dashboard", [390, 200], chainApi());
	const heading = page.getByRole("heading", { name: "Service map" });
	/** The layouts of the map once its boxes and lines are read. */
	const layouts = () =>
		queryClient
			.getQueryCache()
			.findAll({ queryKey: ["service-map-layout"] })
			.filter(({ queryKey }) => (queryKey[2] as unknown[]).length > 0);
	await expect.poll(() => layouts().length).toBeGreaterThan(0);
	expect(layouts().map(({ state }) => [state.fetchStatus, state.status])).toEqual([["idle", "pending"]]);
	heading.element().scrollIntoView();
	await expect.element(box("b")).toBeVisible();
});

test("a map that opens whole has nothing to scroll to", async () => {
	const readers = ["a", "b", "c", "d", "e", "f"];
	const usedBy = readers.map((slug) => ({
		resourceSlug: slug,
		references: [{ variable: "G_URL", key: "PUBLIC_URL" }],
	}));
	const api = mapApi(
		"PUBLIC_URL",
		[...readers, "g"].map((slug) => service(slug, ["us-ca-1"])),
	).on(ResourceService, { listResourceOutputs: () => ({ resources: [{ resourceSlug: "g", usedBy }] }) });
	await setup("map", [1280, 800], api, VARIABLES);
	await expect.element(box("f")).toBeInTheDocument();
	await expect.element(page.getByText("81%", { exact: true })).not.toBeInTheDocument();
	expect(scroller().scrollHeight).toBeLessThanOrEqual(scroller().clientHeight);
});

/** Whether the element is inside the map's frame. */
function inFrame(element: Element) {
	const [frame, rect] = [scroller().getBoundingClientRect(), element.getBoundingClientRect()];
	return rect.left >= frame.left - 1 && rect.right <= frame.right + 1;
}

test.each(["map", "dashboard"] as const)("focusing a box out of view on the %s brings it into view", async (view) => {
	await setup(view, [390, 844], chainApi(), VARIABLES);
	if (view === "dashboard") await showWidget();
	await expect.element(box("d")).toBeInTheDocument();
	expect(inFrame(box("d").element())).toBe(false);
	(box("d").element() as HTMLElement).focus();
	await expect.poll(() => inFrame(box("d").element())).toBe(true);
});

test("a map too wide to read opens on its first problem", async () => {
	await setup("map", [390, 844], degradedChain(), VARIABLES);
	await expect.element(box("d")).toBeInTheDocument();
	await expect.poll(() => inFrame(box("d").element())).toBe(true);
});

test("the widget opened on a problem says there is more to the left", async () => {
	await setup("dashboard", [390, 844], degradedChain());
	await showWidget();
	await expect.element(page.getByRole("img", { name: "More of the map to the left" })).toBeVisible();
});

test("a finger drags the map on a phone", async () => {
	await touchScreen();
	await setup("map", [390, 844], chainApi(), VARIABLES);
	await expect.element(box("b")).toBeVisible();
	await swipe(scroller(), -150, 0);
	await expect.poll(() => scroller().scrollLeft).toBeGreaterThan(0);
});

test("on a phone the widget takes a sideways swipe and leaves an upward one to the dashboard", async () => {
	await touchScreen();
	await setup("dashboard", [390, 500], chainApi());
	await showWidget();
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
