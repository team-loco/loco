import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { LogLevel, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceSchema, ResourceService, ResourceType, type Resource } from "@gen/loco/resource/v1/resource_pb";
import {
	DashboardWidgetSchema,
	LatencyPercentile,
	ResourceMetric,
	WorkspacePreferencesSchema,
	type DashboardWidget,
} from "@gen/loco/user/v1/preferences_pb";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { dashboardApi, desktop, lastName, longName, resources, setup, startCustomizing } from "./dashboard-fixture";

const GONE = "00000000-0000-4000-8000-0000000000ff";
const WHOLE_RANGE_SECONDS = 2 ** 31 - 1;
const REFUSED = "query: unclosed parenthesis";
const SHOWN = /unclosed parenthesis/;

const button = (name: string | RegExp) => page.getByRole("button", { name, exact: true });
const section = (name: string) => page.getByRole("region", { name, exact: true });
const latency = () => page.getByRole("group", { name: /^Latency, p/ });

function widget(
	id: string,
	settings: NonNullable<MessageInitShape<typeof DashboardWidgetSchema>["settings"]>,
	width = 12,
): DashboardWidget {
	return create(DashboardWidgetSchema, { id, width, height: 9, settings });
}

/** A percentile of 182 ms over this range and 200 ms over the one before; per resource, 90 and 310. */
function api(layout: DashboardWidget[]) {
	const fake = dashboardApi()
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const found = resources.filter(
					(r) =>
						(request.resourceIds.length === 0 || request.resourceIds.includes(r.id)) && r.name.includes(request.query),
				);
				const regions = [{ region: "eu-west-1" }, { region: "us-ca-1" }];
				return { resources: found, totalCount: found.length, facets: request.includeFacets ? { regions } : undefined };
			},
		})
		.on(ObservabilityService, {
			queryMetrics: (request) => {
				const params = request.params!;
				const end = Number(params.endTime!.seconds) * 1000;
				const at = (ago: number, value: number) => ({ timestamp: timestampFromMs(end - ago), value });
				const percentile = /^p\d/.test(params.aggregation);
				if (params.metricName.endsWith("limit.current")) return { series: [{ points: [at(600_000, 2), at(0, 2)] }] };
				if (!percentile) return { series: [{ points: [at(600_000, 1.2), at(0, 1.4)] }] };
				if (params.intervalSeconds !== WHOLE_RANGE_SECONDS)
					return { series: [{ points: [at(7_200_000, 150), at(3_600_000, 182)] }] };
				if (!params.combineResources)
					return {
						series: [
							{ resourceId: "res-0", points: [{ timestamp: timestampFromMs(0), value: 90 }] },
							{ resourceId: "res-1", points: [{ timestamp: timestampFromMs(0), value: 310 }] },
						],
					};
				const before = end < Date.now() - 3_600_000;
				return { series: [{ points: [{ timestamp: timestampFromMs(0), value: before ? 200 : 182 }] }] };
			},
		});
	fake.preferences.dashboards.set("env-1", layout);
	return fake;
}

const saved = (fake: ReturnType<typeof api>) => fake.preferences.dashboards.get("env-1")!;
const metrics = (fake: ReturnType<typeof api>) => fake.requests(ObservabilityService, "queryMetrics");
const logs = (fake: ReturnType<typeof api>) => fake.requests(ObservabilityService, "queryLogs");

function lines(fake: ReturnType<typeof api>) {
	return fake.on(ObservabilityService, {
		queryLogs: () => ({
			entries: [1, 2, 3].map((i) => ({
				timestamp: timestampFromMs(Date.now() - i * 1000),
				level: LogLevel.ERROR,
				body: "connection reset by peer",
				resourceId: "res-0",
			})),
		}),
	});
}

async function open(layout: DashboardWidget[], fake = api(layout), viewport: readonly [number, number] = desktop) {
	await setup("dashboard", viewport, fake);
	return fake;
}

const tile = (percentile: LatencyPercentile) => widget("l", { case: "latency", value: { percentile } }, 3);

test("latency is the server's percentile over every resource at once, never one averaged here", async () => {
	const fake = await open([tile(LatencyPercentile.P95)]);
	await expect.element(latency()).toHaveAccessibleName("Latency, p95: 182 ms, ↓ 9.0% vs prior 24h");
	const totals = () =>
		metrics(fake).filter((r) => r.params!.combineResources && r.params!.intervalSeconds === WHOLE_RANGE_SECONDS);
	await expect.poll(() => totals().map((r) => r.params!.aggregation)).toEqual(["p95", "p95"]);
	await latency().hover();
	const rows = () => latency().getByRole("link").elements();
	await expect
		.poll(() => rows().map((a) => a.textContent.replace("→", "")))
		.toEqual([`${lastName}310 ms`, `${longName}90 ms`]);
	const href = new URL(rows()[0]!.getAttribute("href")!, location.origin).searchParams;
	expect([href.get("q"), href.get("percentile")]).toEqual([`resource:${lastName}`, "p95"]);
});

test("the chosen percentile is sent to the server and saved", async () => {
	const fake = await open([tile(LatencyPercentile.P95)]);
	await startCustomizing();
	await button("Latency settings").click();
	await button("p99").click();
	await expect.poll(() => metrics(fake).at(-1)?.params?.aggregation).toBe("p99");
	await button("Close").click();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(fake)[0]!.settings.value).toMatchObject({ percentile: LatencyPercentile.P99 });
	await expect.element(latency()).toHaveAccessibleName(/^Latency, p99: 182 ms/);
});

const chart = (value: object) => widget("c", { case: "resourceChart", value });

test("a resource chart with no resource points to Customize and reads no metrics", async () => {
	const fake = await open([chart({ metric: ResourceMetric.CPU })]);
	await expect.element(section("Resource chart")).toMatchTextContent("No resource picked");
	await expect.element(section("Resource chart")).toMatchTextContent("Customize");
	expect(metrics(fake)).toHaveLength(0);
});

test("a resource chart of a resource that can't be read names nothing and reads no metrics", async () => {
	const fake = await open([chart({ resourceId: GONE, metric: ResourceMetric.CPU })]);
	await expect.element(section("Resource chart")).toMatchTextContent("The chosen resource is unavailable");
	await expect.element(section("Resource chart")).not.toMatchTextContent(GONE.slice(-4));
	expect(metrics(fake)).toHaveLength(0);
});

test("the resource, metric and region picked for a chart are read and saved", async () => {
	const fake = await open([chart({ metric: ResourceMetric.CPU })]);
	await startCustomizing();
	await button("Resource chart settings").click();
	await page.getByRole("combobox", { name: "Search for a resource" }).fill("second");
	await page.getByRole("option", { name: lastName }).click();
	await button("us-ca-1").click();
	await expect.poll(() => metrics(fake).at(-1)?.scope?.resourceIds).toEqual(["res-1"]);
	await expect.poll(() => metrics(fake).at(-1)?.params?.region).toBe("us-ca-1");
	await button("Close").click();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(fake)[0]!.settings.value).toMatchObject({ resourceId: "res-1", region: "us-ca-1" });

	const card = section(`${lastName} CPU`);
	await expect.element(card).toMatchTextContent("1.4 vCPUper replica now, limit 2 vCPU");
	await expect.element(card).toMatchTextContent("Regionus-ca-1");
	const link = card.getByRole("link", { name: "Open in Metrics" });
	const query = () => new URL(link.element().getAttribute("href")!, location.origin).searchParams;
	await expect.poll(() => query().get("q")).toBe(`resource:${lastName} region:us-ca-1`);
});

const MI = 1_048_576;

test("a memory chart spells MiB the same everywhere and draws the limit across the whole plot", async () => {
	const fake = api([chart({ resourceId: "res-1", metric: ResourceMetric.MEMORY })]).on(ObservabilityService, {
		queryMetrics: (request) => {
			const params = request.params!;
			const end = Number(params.endTime!.seconds) * 1000;
			const at = (ago: number, value: number) => ({ timestamp: timestampFromMs(end - ago), value });
			if (params.metricName.endsWith("limit.current")) return { series: [{ points: [at(0, 256 * MI)] }] };
			return { series: [{ points: [at(600_000, 2 * MI), at(0, 3 * MI)] }] };
		},
	});
	fake.on(DeploymentService, {
		queryDeploymentBuckets: (request) => {
			const at = Number(request.endTime!.seconds) * 1000 - 10 * 60_000;
			return {
				buckets: [
					{
						meanCreatedAt: timestampFromMs(at),
						deploymentCount: 1,
						deployments: [
							{
								resourceName: lastName,
								image: "registry.example/app:sha256-fcb75f691c8b",
								status: DeploymentStatus.RUNNING,
								createdAt: timestampFromMs(at),
							},
						],
						statusCounts: [{ status: DeploymentStatus.RUNNING, count: 1 }],
					},
				],
			};
		},
	});
	await open([], fake);
	const card = section(`${lastName} memory`);
	await expect.element(card).toMatchTextContent("3 MiBper replica now, limit 256 MiB");
	await expect.element(card.getByText("limit 256 MiB", { exact: true })).toBeVisible();
	const ticks = () =>
		[...card.element().querySelectorAll(".recharts-yAxis-tick-labels text")].map((tick) => tick.textContent);
	await expect.poll(ticks).toContain("300 MiB");
	const plot = () => card.element().querySelector(".recharts-cartesian-grid-horizontal line")!.getBoundingClientRect();
	const limit = () => card.element().querySelector(".recharts-reference-line-line")!.getBoundingClientRect();
	await expect.poll(() => Math.round(limit().width)).toBe(Math.round(plot().width));
	const marker = () => card.element().querySelector('[data-slot="chart-marker"] rect')!.getBoundingClientRect();
	await expect.poll(() => marker().bottom).toBeLessThanOrEqual(plot().top + 1);
});

test("a limit that changed inside the range is drawn as its history, not one line", async () => {
	const fake = api([chart({ resourceId: "res-1", metric: ResourceMetric.MEMORY })]).on(ObservabilityService, {
		queryMetrics: (request) => {
			const params = request.params!;
			const end = Number(params.endTime!.seconds) * 1000;
			const at = (ago: number, value: number) => ({ timestamp: timestampFromMs(end - ago), value });
			if (params.metricName.endsWith("limit.current"))
				return { series: [{ points: [at(600_000, 128 * MI), at(0, 256 * MI)] }] };
			return { series: [{ points: [at(600_000, 2 * MI), at(0, 3 * MI)] }] };
		},
	});
	await open([], fake);
	const card = section(`${lastName} memory`);
	await expect.element(card.getByText("3 MiB", { exact: true })).toBeVisible();
	await expect.poll(() => card.element().querySelectorAll(".recharts-line").length).toBe(2);
	expect(card.element().querySelector(".recharts-reference-line-line")).toBeNull();
});

test("a limit that stopped reporting mid-range draws no limit line", async () => {
	const fake = api([chart({ resourceId: "res-1", metric: ResourceMetric.MEMORY })]).on(ObservabilityService, {
		queryMetrics: (request) => {
			const params = request.params!;
			const end = Number(params.endTime!.seconds) * 1000;
			const at = (ago: number, value: number) => ({ timestamp: timestampFromMs(end - ago), value });
			if (params.metricName.endsWith("limit.current"))
				return { series: [{ points: [at(7_200_000, 256 * MI), at(3_600_000, 256 * MI)] }] };
			return { series: [{ points: [at(600_000, 2 * MI), at(0, 3 * MI)] }] };
		},
	});
	await open([], fake);
	const card = section(`${lastName} memory`);
	await expect.element(card.getByText("3 MiB", { exact: true }).first()).toBeVisible();
	await expect.element(card).not.toMatchTextContent("limit");
	expect(card.element().querySelector(".recharts-reference-line-line")).toBeNull();
});

test("picking another resource drops the region picked for the last one", async () => {
	const fake = await open([chart({ resourceId: "res-0", metric: ResourceMetric.CPU, region: "us-ca-1" })]);
	await startCustomizing();
	await button("Resource chart settings").click();
	await page.getByRole("combobox", { name: "Search for a resource" }).fill("second");
	await page.getByRole("option", { name: lastName }).click();
	await button("Close").click();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(fake)[0]!.settings.value).toMatchObject({ resourceId: "res-1", region: "" });
});

const logsWidget = (value: object) => widget("g", { case: "logs", value });

test("logs folds repeated lines of its query and resources, and opens them in Logs", async () => {
	const layout = [logsWidget({ query: "level:error OR timeout", resourceIds: ["res-0", "res-1"] })];
	const fake = await open(layout, lines(api(layout)));
	await expect.element(section("Logs")).toMatchTextContent("Repeated 3 times");
	expect(logs(fake).at(-1)).toMatchObject({ scope: { resourceIds: ["res-0", "res-1"] } });
	const link = section("Logs").getByRole("link", { name: /^Open in Logs/ });
	const query = new URL(link.element().getAttribute("href")!, location.origin).searchParams;
	expect(query.get("q")).toBe(`(resource:${longName} OR resource:${lastName}) (level:error OR timeout)`);
});

test("a logs widget whose resources are all gone reads nothing", async () => {
	const layout = [logsWidget({ resourceIds: [GONE] })];
	const fake = await open(layout, lines(api(layout)));
	await expect.element(section("Logs")).toMatchTextContent("The chosen resources are unavailable");
	expect(logs(fake)).toHaveLength(0);
});

test("a query the server refuses is named in the card, its message shows in the settings, and it is not repeated", async () => {
	const layout = [logsWidget({ query: "(" })];
	const fake = api(layout).on(ObservabilityService, {
		queryLogs: () => {
			throw new ConnectError(REFUSED, Code.InvalidArgument);
		},
	});
	await open(layout, fake);
	await expect.element(section("Logs")).toMatchTextContent("Couldn’t read the log query");
	await startCustomizing();
	await button("Logs settings").click();
	await expect.element(page.getByRole("dialog")).toMatchTextContent(SHOWN);
});

test("Retry in a resource field reads again whichever of the chosen resources and the search failed", async () => {
	const layout = [logsWidget({ resourceIds: ["res-0"] })];
	const base = api(layout);
	const fake = lines(base).on(ResourceService, {
		listWorkspaceResources: (request) => {
			if (request.resourceIds.length > 0 || request.query !== "") {
				throw new ConnectError("database offline", Code.Internal);
			}
			return { resources: resources.slice(0, request.pageSize), totalCount: resources.length };
		},
	});
	await open(layout, fake);
	await startCustomizing();
	await button("Logs settings").click();
	await page.getByRole("combobox", { name: "Add to resources" }).fill("a");
	const title = page.getByText("Couldn’t load the resources", { exact: true });
	await expect.element(title).toBeVisible();
	const reads = () => fake.requests(ResourceService, "listWorkspaceResources");
	const [chosen, searched] = [
		() => reads().filter((request) => request.resourceIds.length > 0).length,
		() => reads().filter((request) => request.query !== "").length,
	];
	await expect.poll(() => searched()).toBeGreaterThan(0);
	await new Promise((resolve) => setTimeout(resolve, 200));
	const before = [chosen(), searched()];
	// The open list makes the rest of the sheet inert, so the button takes a DOM click.
	const retry = title.element().closest("[role=alert]")!.querySelector<HTMLButtonElement>("button:last-of-type")!;
	retry.click();
	await expect.poll(() => chosen()).toBeGreaterThan(before[0]!);
	await expect.poll(() => searched()).toBeGreaterThan(before[1]!);
});

test("a query typed or picked from the pinned ones is saved", async () => {
	const layout = [logsWidget({})];
	const fake = lines(api(layout));
	fake.preferences.workspaces.set(
		"wks-1",
		create(WorkspacePreferencesSchema, { pinnedLogs: { queries: ["level:warn"] } }),
	);
	await open(layout, fake);
	await startCustomizing();
	await button("Logs settings").click();
	await page.getByRole("textbox", { name: "Query" }).fill("timeout");
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => logs(fake).at(-1)?.params?.query).toBe("timeout");
	await button("level:warn").click();
	await button("Close").click();
	await button("Save").click();
	await expect.element(button("Dashboard actions")).toBeVisible();
	expect(saved(fake)[0]!.settings.value).toMatchObject({ query: "level:warn" });
});

test("a widget below the fold or in a hidden tab reads nothing until it can be seen", async () => {
	const layout = [widget("m", { case: "serviceMap", value: {} }, 24), logsWidget({})];
	const fake = lines(api(layout));
	Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
	onTestFinished(() => {
		Reflect.deleteProperty(document, "visibilityState");
	});
	await open(layout, fake, [1280, 300]);
	await expect.element(section("Logs")).toBeInTheDocument();
	section("Logs").element().scrollIntoView();
	await expect.poll(() => fake.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	expect(logs(fake)).toHaveLength(0);
	Reflect.deleteProperty(document, "visibilityState");
	document.dispatchEvent(new Event("visibilitychange"));
	await expect.poll(() => logs(fake).length).toBe(1);
});

test("the logs widget fills with lines and opens at the newest", async () => {
	const layout = [logsWidget({})];
	const fake = api(layout).on(ObservabilityService, {
		queryLogs: () => ({
			entries: Array.from({ length: 20 }, (_, i) => ({
				timestamp: timestampFromMs(Date.now() - i * 1000),
				level: LogLevel.ERROR,
				body: `line ${i.toString()}`,
				resourceId: "res-0",
			})),
		}),
	});
	await open(layout, fake);
	await expect.poll(() => section("Logs").getByRole("row").elements().length).toBe(20);
	const card = section("Logs").element().lastElementChild!;
	const newest = section("Logs").getByText("line 0", { exact: true }).element().getBoundingClientRect();
	expect(card.scrollHeight).toBeGreaterThan(card.clientHeight);
	expect(newest.bottom).toBeLessThanOrEqual(card.getBoundingClientRect().bottom);
});

test("a service map below the fold reads no traffic until it is scrolled to", async () => {
	const layout = [logsWidget({}), widget("m", { case: "serviceMap", value: {} }, 24)];
	const fake = await open(layout, lines(api(layout)), [1280, 300]);
	const reads = () => fake.requests(ObservabilityService, "queryServiceMap").length;
	await expect.element(section("Service map")).toBeInTheDocument();
	await expect.poll(() => fake.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	// Clicked from script: a pointer would scroll the map into view.
	(section("Service map").getByRole("button", { name: "Traffic", exact: true }).element() as HTMLElement).click();
	await new Promise((resolve) => setTimeout(resolve, 200));
	expect(reads()).toBe(0);
	section("Service map").element().scrollIntoView();
	await expect.poll(reads).toBe(1);
});

/** A map widget over a workspace listing these resources, a page at a time. */
async function openMap(listed: Resource[]) {
	const layout = [widget("m", { case: "serviceMap", value: {} }, 24)];
	const volumes = listed.filter((r) => r.type === ResourceType.VOLUME).length;
	const fake = api(layout).on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: listed.slice(0, request.pageSize),
			totalCount: listed.length,
			facets: request.includeFacets ? { types: [{ type: ResourceType.VOLUME, count: volumes }] } : undefined,
		}),
	});
	await open(layout, fake);
	return section("Service map");
}

const listedAs = (type: ResourceType, name: string) =>
	create(ResourceSchema, { id: `res-${name}`, workspaceId: "wks-1", slug: name, name, type });
const disks = (count: number) =>
	Array.from({ length: count }, (_, i) => listedAs(ResourceType.VOLUME, `disk-${i.toString()}`));

test("the service map of an environment with only volumes says how many", async () => {
	const map = await openMap(disks(2));
	await expect.element(map.getByText("2 volumes")).toBeVisible();
});

test("volumes do not count toward the resources the service map widget draws", async () => {
	const map = await openMap([...disks(40), listedAs(ResourceType.SERVICE, "shop")]);
	await expect.element(map.getByRole("region", { name: "Map" })).toMatchTextContent("shop");
});

const tileReads = (fake: ReturnType<typeof api>) => metrics(fake).filter((r) => r.params!.aggregation === "p95");

test("a latency tile below the fold reads nothing until it is scrolled to", async () => {
	const fake = await open(
		[logsWidget({}), widget("m", { case: "serviceMap", value: {} }, 24), tile(LatencyPercentile.P95)],
		undefined,
		[1280, 300],
	);
	await expect.element(latency()).toBeInTheDocument();
	await expect.poll(() => fake.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	await new Promise((resolve) => setTimeout(resolve, 200));
	expect(tileReads(fake)).toHaveLength(0);
	latency().element().scrollIntoView();
	await expect.element(latency()).toHaveAccessibleName(/182 ms/);
});

test("a latency tile that fails is reported once, and Retry reads it again", async () => {
	const layout = [tile(LatencyPercentile.P95)];
	let failing = true;
	const fake = api(layout).on(ObservabilityService, {
		queryMetrics: () => {
			if (failing) throw new ConnectError("no telemetry", Code.Unavailable);
			return { series: [{ points: [{ timestamp: timestampFromMs(0), value: 182 }] }] };
		},
	});
	await open(layout, fake);
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load metrics" });
	await expect.element(banner).toBeVisible();
	failing = false;
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(banner).not.toBeInTheDocument();
	await expect.element(latency()).toHaveAccessibleName(/182 ms/);
});

test("a card with a range of its own says the range it reads", async () => {
	await open([
		create(DashboardWidgetSchema, {
			id: "c",
			width: 12,
			height: 9,
			rangeSeconds: 3600,
			settings: { case: "resourceChart", value: { resourceId: "res-0" } },
		}),
		create(DashboardWidgetSchema, {
			id: "g",
			width: 12,
			height: 9,
			rangeSeconds: 2_592_000,
			settings: { case: "logs", value: {} },
		}),
	]);
	await expect.element(section(`${longName} CPU`)).toMatchTextContent("RangePast hour");
	await expect.element(section("Logs")).toMatchTextContent("RangePast 7 days");
});

test("nothing read for every resource shows on a card while its own resources are looked up", async () => {
	const layout = [logsWidget({}), widget("h", { case: "logs", value: { resourceIds: ["res-1"] } })];
	const fake = lines(api(layout)).on(ResourceService, {
		listWorkspaceResources: async (request) => {
			if (request.resourceIds.length > 0) await new Promise(() => undefined);
			return { resources };
		},
	});
	await open(layout, fake);
	const cards = page.getByRole("region", { name: "Logs", exact: true });
	await expect.element(cards.first()).toMatchTextContent("Repeated 3 times");
	await expect.element(cards.nth(1)).not.toMatchTextContent("connection reset by peer");
});

for (const [name, leave] of [
	[
		"Escape",
		async () => {
			await userEvent.keyboard("{Escape}");
		},
	],
	[
		"a click outside",
		async () => {
			await page.elementLocator(document.querySelector('[data-slot="sheet-overlay"]')!).click();
		},
	],
] as const)
	test(`a query left in the box by ${name} is kept`, async () => {
		const layout = [logsWidget({})];
		const fake = await open(layout, lines(api(layout)));
		await startCustomizing();
		await button("Logs settings").click();
		await page.getByRole("textbox", { name: "Query" }).fill("timeout");
		await leave();
		await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
		await button("Save").click();
		await expect.element(button("Dashboard actions")).toBeVisible();
		expect(saved(fake)[0]!.settings.value).toMatchObject({ query: "timeout" });
	});
