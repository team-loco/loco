import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ResourceDomainSchema } from "@gen/loco/domain/v1/domain_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { desktop, setup } from "../dashboard/dashboard-fixture";
import { API, TRAFFIC, WEB, box, lines, mapApi, service } from "./map-fixture";

const START = Date.parse("2026-12-28T10:00:00Z");
const END = Date.parse("2026-12-28T10:30:00Z");
const DAY_MS = 86_400_000;

const read = (calls: { caller?: string; callee?: string; mostlyFailed?: boolean }[] = []) => ({
	lines: calls.map(({ caller = WEB.id, callee = API.id, mostlyFailed = false }) => ({
		callerResourceId: caller,
		calleeResourceId: callee,
		mostlyFailed,
	})),
	readStartTime: timestampFromMs(START),
	readEndTime: timestampFromMs(END),
});

const PUBLIC_WEB = service("web", ["us-ca-1"]);
PUBLIC_WEB.domains = [create(ResourceDomainSchema, { environmentId: "env-1", domain: "web.example.test" })];

/** The API with `web` public, answering `requests` to it, `errors` of them failed. */
function publicApi(requests: number, errors: number, map = read([{}])) {
	return mapApi("PUBLIC_URL", [PUBLIC_WEB, API]).on(ObservabilityService, {
		queryServiceMap: () => map,
		queryMetrics: ({ params }) => ({
			series: [
				{
					resourceId: PUBLIC_WEB.id,
					points: [
						{
							timestamp: timestampFromMs(START),
							value: params?.metricName === "cluster.upstream_rq_xx" ? errors : requests,
						},
					],
				},
			],
		}),
	});
}

const trafficApi = (map = read([{}])) => mapApi().on(ObservabilityService, { queryServiceMap: () => map });

const showLines = async (name: "Traffic" | "Variables") => {
	await page.getByRole("group", { name: "Lines" }).getByRole("button", { name, exact: true }).click();
};
const line = (name: string) => page.getByRole("button", { name, exact: true });
const marks = () => document.querySelectorAll('[role="region"] [data-mark="failing"]').length;

test("the traffic map draws the calls seen and names the period read", async () => {
	const api = trafficApi();
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect
		.element(page.getByText(/^Calls seen from .* to .*\. Only calls seen in that time have a line\./))
		.toBeVisible();
	expect(lines("traffic")).toBe(1);
	expect(lines("reference")).toBe(0);
	expect(marks()).toBe(0);
	const [request] = api.requests(ObservabilityService, "queryServiceMap");
	expect(request!.scope?.environmentId).toBe("env-1");
	// A caller who reads the workspace names no resource.
	expect(request!.scope?.resourceIds).toEqual([]);
	expect(Number(request!.endTime!.seconds - request!.startTime!.seconds)).toBe(DAY_MS / 1000);
	// No resource is public, so there is no Internet and nothing to ask about it.
	await expect.element(page.getByRole("group", { name: "Internet" })).not.toBeInTheDocument();
	expect(api.requests(ObservabilityService, "queryMetrics")).toHaveLength(0);
});

test("a mostly failing line is marked and named, not only coloured", async () => {
	await setup("map", desktop, trafficApi(read([{ mostlyFailed: true }])), TRAFFIC);
	await expect.element(line("web calls api, most calls failing")).toBeInTheDocument();
	expect(lines("failing")).toBe(1);
	expect(marks()).toBe(1);
	await box("web").click();
	const calls = page.getByRole("region", { name: "Calls", exact: true });
	await expect.element(calls.getByRole("button", { name: "api" })).toBeVisible();
	await expect.element(calls.getByText("Most calls failing")).toBeVisible();
	await expect.element(page.getByRole("region", { name: "Called by" }).getByText("None seen")).toBeVisible();
});

test.each([
	[100, 2, "Internet calls web"],
	[100, 51, "Internet calls web, most calls failing"],
])("%i public requests with %i failed draw the line from the Internet", async (requests, errors, name) => {
	const api = publicApi(requests, errors);
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line(name)).toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Internet" })).toBeVisible();
	const asked = api.requests(ObservabilityService, "queryMetrics");
	expect(asked.map((q) => [q.params?.metricName, q.params?.aggregation, q.scope?.resourceIds])).toEqual([
		["cluster.upstream_rq_completed", "increase", [WEB.id]],
		["cluster.upstream_rq_xx", "increase", [WEB.id]],
	]);
	// The requests are counted over the period the traces were read.
	expect(Number(asked[0]!.params!.startTime!.seconds)).toBe(START / 1000);
	expect(Number(asked[0]!.params!.endTime!.seconds)).toBe(END / 1000);
});

test("with no traces or requests the Internet calls the public service and not the private one", async () => {
	const api = mapApi("PUBLIC_URL", [PUBLIC_WEB, API]).on(ObservabilityService, {
		queryServiceMap: () => ({ lines: [] }),
	});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("Internet calls web")).toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Internet" })).toBeVisible();
	expect(lines("traffic")).toBe(1);
	await expect.element(line("Internet calls api")).not.toBeInTheDocument();
});

test("with no read period the Internet still calls the public service", async () => {
	const api = mapApi("PUBLIC_URL", [PUBLIC_WEB, API]).on(ObservabilityService, {
		queryServiceMap: () => ({ lines: [{ callerResourceId: WEB.id, calleeResourceId: API.id }] }),
	});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("Internet calls web")).toBeInTheDocument();
	expect(api.requests(ObservabilityService, "queryMetrics")).toHaveLength(0);
});

test("a failed count of the public requests keeps the calls between resources", async () => {
	const api = publicApi(10, 0).on(ObservabilityService, {
		queryMetrics: () => {
			throw new ConnectError("clickhouse offline", Code.Internal);
		},
	});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByRole("alert").getByText("Couldn’t load the calls from the internet")).toBeVisible();
	await expect.element(line("Internet calls web")).toBeInTheDocument();
	expect(marks()).toBe(0);
});

const corners = (...elements: Element[]) =>
	elements.map((element) => {
		const { x, y } = element.getBoundingClientRect();
		return [Math.round(x), Math.round(y)];
	});
const toggle = () => page.getByRole("group", { name: "Lines" }).element();
const boxes = () => [box("web").element(), box("api").element()];

test("changing the lines moves neither a box nor the toggle", async () => {
	await setup("map", desktop, trafficApi(), TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	const at = corners(toggle(), ...boxes());
	await showLines("Variables");
	await expect.poll(() => lines("reference")).toBe(1);
	expect(corners(toggle(), ...boxes())).toEqual(at);
	await showLines("Traffic");
	await expect.element(line("web calls api")).toBeInTheDocument();
	expect(corners(toggle(), ...boxes())).toEqual(at);
});

test("the Internet's box is on the traffic map alone", async () => {
	await setup("map", desktop, publicApi(10, 0), TRAFFIC);
	const internet = page.getByRole("group", { name: "Internet" });
	await expect.element(internet).toBeVisible();
	const at = corners(toggle());
	await showLines("Variables");
	await expect.poll(() => lines("reference")).toBe(1);
	await expect.element(internet).not.toBeInTheDocument();
	expect(corners(toggle())).toEqual(at);
});

test("dropping the leftmost box leaves the others where they are", async () => {
	await setup("map", desktop, publicApi(10, 0), TRAFFIC);
	await expect.element(line("Internet calls web")).toBeInTheDocument();
	const api = corners(box("api").element());
	const web = corners(box("web").element());
	await userEvent.dragAndDrop(box("web"), page.getByRole("region", { name: "Map" }), {
		targetPosition: { x: 700, y: 60 },
	});
	await expect.element(page.getByRole("button", { name: "Save layout" })).toBeVisible();
	expect(corners(box("web").element())).not.toEqual(web);
	expect(corners(box("api").element())).toEqual(api);
});

test("a box dropped left of the Internet leaves it and the other lines where they are", async () => {
	const publicWith = (slug: string) => {
		const made = service(slug, ["us-ca-1"]);
		made.domains = [create(ResourceDomainSchema, { environmentId: "env-1", domain: `${slug}.example.test` })];
		return made;
	};
	const api = mapApi("PUBLIC_URL", ["echo", "hotrod", "nginx"].map(publicWith)).on(ObservabilityService, {
		queryServiceMap: () => ({ lines: [] }),
	});
	api.on(ResourceService, { listResourceOutputs: () => ({}) });
	await setup("map", desktop, api, TRAFFIC);
	const seen = () => [
		page.getByRole("group", { name: "Internet" }).element(),
		...["Internet calls echo", "Internet calls hotrod"].map((name) => line(name).element()),
	];
	await expect.element(line("Internet calls nginx")).toBeInTheDocument();
	const before = corners(...seen());
	const paths = () =>
		seen()
			.slice(1)
			.map((path) => path.getAttribute("d"));
	const drawn = paths();
	await userEvent.dragAndDrop(box("nginx"), page.getByRole("region", { name: "Map" }), {
		targetPosition: { x: 110, y: 260 },
	});
	await expect.element(page.getByRole("button", { name: "Save layout" })).toBeVisible();
	const [internet] = seen();
	expect(box("nginx").element().getBoundingClientRect().x).toBeLessThan(internet!.getBoundingClientRect().x);
	// The drop scrolls a zoomed map, which settles within a pixel.
	for (const [i, [x, y]] of corners(...seen()).entries())
		expect(Math.hypot(x! - before[i]![0]!, y! - before[i]![1]!)).toBeLessThanOrEqual(1);
	expect(paths()).toEqual(drawn);
});

test("the slash key goes to the resource filter", async () => {
	await setup("map", desktop, trafficApi(), TRAFFIC);
	await expect.element(box("web")).toBeVisible();
	await userEvent.keyboard("/");
	const filter = page.getByRole("textbox", { name: "Filter resources" });
	await expect.element(filter).toHaveFocus();
	await expect.element(filter).toHaveValue("");
});

test("too much traffic says so and offers the variables", async () => {
	await setup(
		"map",
		desktop,
		mapApi().on(ObservabilityService, { queryServiceMap: () => ({ tooMuchTraffic: true }) }),
		TRAFFIC,
	);
	await expect.element(page.getByText("There is too much traffic", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: "Show variables" }).click();
	await expect.poll(() => lines("reference")).toBe(1);
});

test("a failed read of the traffic is an error that can be retried", async () => {
	let fail = true;
	await setup(
		"map",
		desktop,
		mapApi().on(ObservabilityService, {
			queryServiceMap: () => {
				if (fail) throw new ConnectError("clickhouse offline", Code.Internal);
				return read([{}]);
			},
		}),
		TRAFFIC,
	);
	const banner = page.getByRole("alert");
	await expect.element(banner.getByText("Couldn’t load the traffic lines")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	fail = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(banner).not.toBeInTheDocument();
});

test("someone who reads only the resources sees the calls between them", async () => {
	const api = trafficApi().on(TokenService, {
		getScopes: () => ({
			scopes: [WEB, API].map((r) => ({ entityType: EntityType.RESOURCE, entityId: r.id, scope: Scope.READ })),
		}),
	});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText("Lines need read access", { exact: false })).not.toBeInTheDocument();
	expect(api.requests(ObservabilityService, "queryServiceMap")[0]!.scope?.resourceIds).toEqual([API.id, WEB.id]);
	await expect.element(page.getByText("Calls were read for", { exact: false })).not.toBeInTheDocument();
});

test("a read that names resources stops at 100 and says how many it covers", async () => {
	const many = Array.from({ length: 101 }, (_, i) => service(`r${String(i).padStart(3, "0")}`, ["us-ca-1"]));
	const api = mapApi("PUBLIC_URL", many)
		.on(ObservabilityService, { queryServiceMap: () => read() })
		.on(TokenService, {
			getScopes: () => ({
				scopes: many.map((r) => ({ entityType: EntityType.RESOURCE, entityId: r.id, scope: Scope.READ })),
			}),
		});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(page.getByText("Calls were read for 100 of 101 resources.")).toBeVisible();
	expect(api.requests(ObservabilityService, "queryServiceMap")[0]!.scope?.resourceIds).toHaveLength(100);
});

test("the lines stand while a changed set of resources is read", async () => {
	let resources = [WEB, API];
	let reads = 0;
	const api = mapApi()
		.on(ResourceService, { listWorkspaceResources: () => ({ resources }) })
		.on(ObservabilityService, {
			queryServiceMap: async () => {
				reads += 1;
				if (reads > 1) await new Promise(() => {});
				return read([{}]);
			},
		});
	const { queryClient } = await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	const added = service("docs", ["us-ca-1"]);
	added.domains = [create(ResourceDomainSchema, { environmentId: "env-1", domain: "docs.example.test" })];
	resources = [WEB, API, added];
	void queryClient.refetchQueries({ predicate: (query) => query.queryKey[0] !== "service-map-traffic" });
	await expect.poll(() => reads).toBe(2);
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText("Reading traffic…")).not.toBeInTheDocument();
});

test("another environment never shows the lines of the one left", async () => {
	const inBoth = [WEB, API].map((r) =>
		create(ResourceSchema, {
			...r,
			environments: [...r.environments, { ...r.environments[0]!, environmentId: "env-2" }],
		}),
	);
	const api = mapApi("PUBLIC_URL", inBoth)
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
					{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
				],
			}),
		})
		.on(ObservabilityService, {
			queryServiceMap: async ({ scope }) => {
				if (scope?.environmentId === "env-2") await new Promise(() => {});
				return read([{}]);
			},
		});
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	history.pushState(null, "", `${location.pathname}?env=staging&lines=traffic`);
	dispatchEvent(new PopStateEvent("popstate"));
	await expect.element(page.getByText("Reading traffic…")).toBeVisible();
	await expect.element(line("web calls api")).not.toBeInTheDocument();
});

/** Puts the tab in the background, or brings it back. */
function setTab(state: DocumentVisibilityState) {
	Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state });
	document.dispatchEvent(new Event("visibilitychange"));
}

/** Fakes the clock the poll runs on, and undoes a hidden tab afterwards. */
function fakeClock() {
	vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
	onTestFinished(() => {
		vi.useRealTimers();
		Reflect.deleteProperty(document, "visibilityState");
	});
}
const MINUTE_MS = 60_000;

test("the traffic is read every five minutes, and not in a hidden tab or behind the variables", async () => {
	fakeClock();
	const api = trafficApi();
	const reads = () => api.requests(ObservabilityService, "queryServiceMap").length;
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(line("web calls api")).toBeInTheDocument();
	expect(reads()).toBe(1);
	await showLines("Variables");
	await showLines("Traffic");
	await vi.advanceTimersByTimeAsync(4 * MINUTE_MS);
	expect(reads()).toBe(1);
	await vi.advanceTimersByTimeAsync(MINUTE_MS + 1000);
	await expect.poll(reads).toBe(2);
	setTab("hidden");
	await vi.advanceTimersByTimeAsync(15 * MINUTE_MS);
	expect(reads()).toBe(2);
	setTab("visible");
	await expect.poll(reads).toBe(3);
	await showLines("Variables");
	await vi.advanceTimersByTimeAsync(15 * MINUTE_MS);
	expect(reads()).toBe(3);
});

test("coming back to the map does not retry a failed read before the next poll", async () => {
	fakeClock();
	const api = mapApi().on(ObservabilityService, {
		queryServiceMap: () => {
			throw new ConnectError("clickhouse offline", Code.Internal);
		},
	});
	const reads = () => api.requests(ObservabilityService, "queryServiceMap").length;
	await setup("map", desktop, api, TRAFFIC);
	await expect.element(page.getByText("Couldn’t load the traffic lines")).toBeVisible();
	setTab("hidden");
	setTab("visible");
	await showLines("Variables");
	await showLines("Traffic");
	await expect.element(page.getByText("Couldn’t load the traffic lines")).toBeVisible();
	expect(reads()).toBe(1);
	await vi.advanceTimersByTimeAsync(5 * MINUTE_MS + 1000);
	await expect.poll(reads).toBe(2);
});

test("the widget shows its variables, and the calls seen on request", async () => {
	const api = trafficApi().on(ResourceService, { listResourceOutputs: () => ({}) });
	await setup("dashboard", desktop, api);
	await expect.element(box("web")).toBeVisible();
	expect(api.requests(ObservabilityService, "queryServiceMap")).toHaveLength(0);
	await showLines("Traffic");
	await expect.element(line("web calls api")).toBeInTheDocument();
	await expect.element(page.getByText("Calls seen from", { exact: false })).toBeVisible();
	await expect
		.element(page.getByRole("link", { name: "Open map" }))
		.toHaveAttribute("href", expect.stringContaining("lines=traffic"));
});
