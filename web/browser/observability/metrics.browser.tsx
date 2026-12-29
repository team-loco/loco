import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { controlsApi, pilot, points, renderControls, resources, stamp, regions } from "./controls-fixture";
import { syntaxError } from "./trace-fixture";
const curves = (name = "CPU over time") =>
	document.querySelector(`[aria-label="${name}"]`)!.querySelectorAll(".recharts-line");
const namedRegions = (query: string) => query.match(/(?<=region:)[\w-]+/g);
const applied = (router: Awaited<ReturnType<typeof renderControls>>["router"]) =>
	new URLSearchParams(router.state.location.search).get("q");
const button = (name: string) => page.getByRole("button", { name, exact: true });
const metricRequests = (api: ReturnType<typeof controlsApi>) => api.requests(ObservabilityService, "queryMetrics");
function regionalApi() {
	return controlsApi().on(ObservabilityService, {
		queryMetrics: (req) => ({
			series: (req.params!.combineResources ? [""] : req.scope!.resourceIds).flatMap((resourceId) =>
				(namedRegions(req.params!.query) ?? regions).flatMap((region) =>
					(req.byPod ? ["pod-a", "pod-b"] : [""]).map((pod) => ({
						resourceId,
						labels: { "loco.region": region, "loco.replica": pod },
						points,
					})),
				),
			),
		}),
	});
}

test("metric scopes, replica and region selection preserve filters in path breakdown and View logs", async () => {
	const api = regionalApi();
	api.on(ObservabilityService, {
		queryRequestMetrics: (req) => {
			if (req.path === "broad")
				throw new ConnectError(
					"Path breakdown is too broad. Shorten the time range or filter paths.",
					Code.FailedPrecondition,
				);
			return {
				buckets: [
					{ timestamp: points[2]!.timestamp, region: "us-ca-1", path: "/products/123", requests: 1n, p95Millis: 74 },
				],
			};
		},
	});
	const { router } = await renderControls(api, "&view=metrics&range=1h");
	await expect.poll(() => curves().length).toBe(4);
	expect(
		api
			.requests(ObservabilityService, "queryMetrics")
			.every((req) => req.params!.byRegion && req.params!.combineResources),
	).toBe(true);
	expect(api.requests(ResourceService, "listWorkspaceResources").every((req) => req.pageSize <= 20)).toBe(true);
	expect(
		api
			.requests(ObservabilityService, "queryMetrics")
			.some((req) => req.params!.metricName === "k8s.pod.cpu.usage" && req.params!.sumPods),
	).toBe(true);
	await page.getByRole("button", { name: "All resources", exact: true }).click();
	const picker = page.getByRole("dialog", { name: "Filter by resources", exact: true });
	await picker.getByPlaceholder("Search resources…").fill(pilot.name);
	await picker.getByRole("option", { name: pilot.name, exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => router.state.location.search).toContain("controls-pilot");
	await expect.element(page.getByText(/\d+ \/ \d+ replicas ready/)).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { name: "Resource activity", exact: true })).toBeVisible();
	const display = page
		.getByRole("region", { name: "Requests", exact: true })
		.getByRole("group", { name: "Request display" });
	await display.getByRole("button", { name: "Total", exact: true }).click();
	await expect
		.element(display.getByRole("button", { name: "Total", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await display.getByRole("button", { name: "Rate", exact: true }).click();
	await page
		.getByRole("group", { name: "Replica view", exact: true })
		.getByRole("button", { name: "Per replica", exact: true })
		.click();
	await expect.poll(() => curves().length).toBe(8);
	const byPod = api.requests(ObservabilityService, "queryMetrics").filter((req) => req.byPod);
	expect(byPod.length).toBeGreaterThan(0);
	expect(
		byPod.every(
			(req) =>
				req.scope!.resourceIds.length === 1 && req.scope!.resourceIds[0] === pilot.id && !req.params!.combineResources,
		),
	).toBe(true);
	await page.getByRole("button", { name: "All regions", exact: true }).click();
	await page.getByRole("option", { name: "us-ca-1", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => curves().length).toBe(2);
	await expect.poll(() => curves("Memory over time").length).toBe(2);
	await page.getByRole("button", { name: "us-ca-1", exact: true }).click();
	await expect.element(page.getByRole("option", { name: "eu-de-1", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	expect(api.requests(ObservabilityService, "queryRequestMetrics")).toHaveLength(0);
	const byPath = page.getByRole("button", { name: "By path", exact: true });
	await expect.element(byPath).toHaveAttribute("aria-pressed", "false");
	await byPath.click();
	await expect.element(byPath).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByRole("listitem").filter({ hasText: "/products/123" })).toBeVisible();
	expect(api.requests(ObservabilityService, "queryRequestMetrics").at(-1)).toMatchObject({
		resourceIds: [pilot.id],
		query: "resource:controls-pilot region:us-ca-1",
	});
	const filter = page.getByRole("combobox", { name: "Filter paths", exact: true });
	expect(document.querySelector("#metric-paths option")?.getAttribute("value")).toBe("/products/123");
	await expect.element(page.getByRole("button", { name: "Clear search", exact: true })).not.toBeInTheDocument();
	await filter.fill("broad");
	await page.getByRole("button", { name: "Apply", exact: true }).click();
	const broad = page.getByRole("alert").filter({ hasText: "Couldn’t load response time" });
	await expect.element(broad).toBeVisible();
	await expect.element(broad).toMatchTextContent("The query covers too much data.");
	await expect.element(broad).not.toMatchTextContent("Path breakdown is too broad");
	await filter.fill("products");
	await page.getByRole("button", { name: "Apply", exact: true }).click();
	await expect.element(page.getByRole("listitem").filter({ hasText: "/products/123" })).toBeVisible();
	await page.getByRole("button", { name: "Clear search", exact: true }).click();
	await expect.element(filter).toHaveValue("");
	await expect.poll(() => api.requests(ObservabilityService, "queryRequestMetrics").at(-1)?.path).toBe("");
	await byPath.click();
	await expect.element(byPath).toHaveAttribute("aria-pressed", "false");
	const chart = page.elementLocator(document.querySelector('[aria-label="CPU over time"]')!);
	await chart.click({ position: { x: chart.element().getBoundingClientRect().width / 2, y: 70 } });
	await page.getByRole("menuitem", { name: "View logs", exact: true }).click();
	await expect.poll(() => router.state.location.search).toContain("view=logs");
	expect(decodeURIComponent(router.state.location.search)).toContain("controls-pilot");
	expect(decodeURIComponent(router.state.location.search)).toContain("us-ca-1");
});

for (const [selection, traffic] of [
	["resource:controls-alpha", false],
	["(resource:controls-alpha OR resource:controls-zeta)", false],
	["(resource:controls-alpha OR resource:controls-pilot)", true],
] as const) {
	test(`metric traffic visibility resolves selected resource networking for ${selection}`, async () => {
		const api = regionalApi();
		const held = api.hold<{ resource: typeof pilot }>();
		let pending = selection === "resource:controls-alpha";
		api.on(ResourceService, {
			getResource: async (req) => {
				if (pending) return await held.response;
				return { resource: resources.find((r) => req.key.case === "slugKey" && r.slug === req.key.value.slug) };
			},
		});
		await renderControls(api, `&view=metrics&q=${encodeURIComponent(selection)}`);
		await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).toBeVisible();
		if (pending) {
			await expect.element(page.getByRole("heading", { name: "Traffic", exact: true })).toBeVisible();
			pending = false;
			held.release({ resource: resources[1]! });
		}
		await expect.poll(() => curves().length).toBe(selection.includes(" OR ") ? 8 : 4);
		const heading = page.getByRole("heading", { name: "Traffic", exact: true });
		if (traffic) await expect.element(heading).toBeVisible();
		else await expect.element(heading).not.toBeInTheDocument();
	});
}

test("the dropdowns write one query, send it and read it back from the URL", async () => {
	const api = regionalApi();
	const { router } = await renderControls(api, "&view=metrics&range=1h");
	await button("All resources").click();
	await page.getByRole("option", { name: "controls-alpha", exact: true }).click();
	await page.getByRole("option", { name: "controls-pilot", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => applied(router)).toBe("(resource:controls-alpha OR resource:controls-pilot)");
	await button("All regions").click();
	await page.getByRole("option", { name: "us-ca-1", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	const query = "(resource:controls-alpha OR resource:controls-pilot) region:us-ca-1";
	await expect.poll(() => applied(router)).toBe(query);
	await expect.element(button("2 resources")).toBeVisible();
	await expect.element(button("us-ca-1")).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Metrics query" })).not.toBeInTheDocument();
	await expect.poll(() => metricRequests(api).at(-1)?.params?.query).toBe(query);
	expect(metricRequests(api).at(-1)?.scope?.resourceIds).toEqual(["controls-1", "controls-0"]);
	expect(metricRequests(api).at(-1)?.params?.regions).toEqual([]);
});

for (const query of ["resource:controls-pilot OR team:a", "-resource:controls-alpha", "resource:controls-*"]) {
	test(`the dropdowns can't write ${query}: it is sent whole, shown, and replaced by a choice`, async () => {
		const api = regionalApi();
		const { router } = await renderControls(api, `&view=metrics&range=1h&q=${encodeURIComponent(query)}`);
		const item = page.getByRole("group", { name: "Metrics query", exact: true });
		await expect.element(item).toMatchTextContent(query);
		await expect.poll(() => curves().length).toBe(4);
		expect(metricRequests(api).length).toBeGreaterThan(0);
		for (const request of metricRequests(api)) {
			expect(request.params!.query).toBe(query);
			expect(request.scope!.resourceIds).toEqual([]);
			expect(request.readableResources).toBe(true);
		}
		await expect.element(button("All resources")).not.toBeInTheDocument();
		await button("Resources").click();
		await page.getByRole("option", { name: "controls-alpha", exact: true }).click();
		await userEvent.keyboard("{Escape}");
		await expect.poll(() => applied(router)).toBe("resource:controls-alpha");
		await expect.element(item).not.toBeInTheDocument();
	});
}

test("a query the API rejects shows its error, and Clear restores every resource", async () => {
	const api = regionalApi();
	const message = "metrics have no message to search; filter by key:value";
	const answer = api.on(ObservabilityService, {
		queryMetrics: (req) => {
			if (req.params!.query !== "") throw syntaxError(message, 1);
			return { series: [{ resourceId: "", labels: { "loco.region": "us-ca-1" }, points }] };
		},
	});
	const { router } = await renderControls(
		answer,
		`&view=metrics&range=1h&q=${encodeURIComponent("timeout OR resource:controls-pilot")}`,
	);
	await expect.element(page.getByRole("alert")).toMatchTextContent(message);
	await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).not.toBeInTheDocument();
	await button("Clear").click();
	await expect.poll(() => applied(router)).toBeNull();
	await expect.poll(() => curves().length).toBe(1);
	await expect.element(button("All resources")).toBeVisible();
});

test("a selection past the term limit shows the error and keeps the lists to deselect from", async () => {
	const codes = Array.from({ length: 101 }, (_, i) => `r-${i}`);
	const api = regionalApi().on(ObservabilityService, {
		queryMetrics: (req) => {
			if (req.params!.query.split(" OR ").length > 100) throw syntaxError("query has more than 100 terms", 1);
			return { series: [{ resourceId: "", labels: { "loco.region": "us-ca-1" }, points }] };
		},
	});
	const q = `(${codes.map((code) => `region:${code}`).join(" OR ")})`;
	await renderControls(api, `&view=metrics&range=1h&q=${encodeURIComponent(q)}`);
	await expect
		.poll(() => document.querySelector("[role=alert]")?.textContent)
		.toBe("Too many resources and regions selected. Deselect some to see metrics.");
	await button("101 regions").click();
	await page.getByRole("option", { name: "r-0", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(button("100 regions")).toBeVisible();
	await expect.poll(() => curves().length).toBe(1);
});

test("a chosen resource that fails to load shows why, keeps the traffic charts and sends no metrics request", async () => {
	const api = regionalApi().on(ResourceService, {
		getResource: () => {
			throw new ConnectError("resource not found", Code.NotFound);
		},
	});
	await renderControls(api, `&view=metrics&q=${encodeURIComponent("resource:gone")}`);
	await expect
		.element(page.getByRole("alert").filter({ hasText: "Couldn’t load the selected resources" }))
		.toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Traffic", exact: true })).toBeVisible();
	expect(metricRequests(api)).toHaveLength(0);
});

test("several charts that fail share one banner and draw empty", async () => {
	const api = regionalApi();
	api.on(ObservabilityService, {
		queryMetrics: (req) => {
			if (req.params?.metricName === "k8s.pod.cpu.usage" || req.params?.metricName === "k8s.pod.memory.working_set")
				throw new ConnectError("database offline", Code.Internal);
			return { series: [] };
		},
	});
	await renderControls(api, "&view=metrics&range=1h");
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load" });
	await expect.element(banner).toHaveLength(1);
	await expect.element(banner).toMatchTextContent(/Couldn’t load CPU and memory/);
	await expect.element(banner).not.toMatchTextContent("database offline");
});

test("a lone metric sample has a visible dot beside a full series", async () => {
	const api = controlsApi().on(ObservabilityService, {
		queryMetrics: () => ({
			series: [
				{ resourceId: pilot.id, points: [{ timestamp: stamp(600000), value: 0.4 }] },
				{ resourceId: resources[1]!.id, points },
			],
		}),
	});
	await renderControls(api, "&view=metrics&range=1h");
	await expect.poll(() => curves().length).toBe(2);
	await expect
		.poll(
			() =>
				document.querySelector('[aria-label="CPU over time"]')!.querySelectorAll(".recharts-line-dots .recharts-dot")
					.length,
		)
		.toBe(1);
});

test("request totals show the recorded count while rates stay per second", async () => {
	const api = controlsApi().on(ObservabilityService, {
		queryMetrics: (req) => {
			if (req.params!.metricName !== "cluster.upstream_rq_completed") return { series: [] };
			const value = req.params!.aggregation === "increase" ? 3 : 0.044;
			return {
				series: [
					{ resourceId: "", labels: { "loco.region": "us-ca-1" }, points: [{ timestamp: stamp(60_000), value }] },
				],
			};
		},
	});
	await renderControls(api, "&view=metrics&range=1h");
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await expect.element(card.getByText("0.04 req/s", { exact: true }).first()).toBeVisible();
	await card.getByRole("button", { name: "Total", exact: true }).click();
	await expect.element(card.getByText("3 requests", { exact: true }).first()).toBeVisible();
	await expect.element(card.getByText("2.64 requests", { exact: true })).not.toBeInTheDocument();
	expect(api.requests(ObservabilityService, "queryMetrics").at(-1)?.params?.aggregation).toBe("increase");
});

const requestCounts = (regionValues: Record<string, number[]>) =>
	controlsApi().on(ObservabilityService, {
		queryMetrics: (req) => {
			if (req.params!.metricName !== "cluster.upstream_rq_completed") return { series: [] };
			return {
				series: Object.entries(regionValues).map(([region, values]) => ({
					resourceId: "",
					labels: { "loco.region": region },
					points: values.map((value, i) => ({ timestamp: stamp((values.length - i) * 60_000), value })),
				})),
			};
		},
	});

test("the request total is the sum of every bucket in the range", async () => {
	await renderControls(requestCounts({ "us-ny-1": [4, 1, 1] }), "&view=metrics&range=1h&requests=Total");
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await expect.element(card.getByText("6 requests", { exact: true })).toBeVisible();
});

test("the request total adds up every region shown", async () => {
	await renderControls(
		requestCounts({ "us-ny-1": [4, 1, 1], "eu-de-1": [2, 2] }),
		"&view=metrics&range=1h&requests=Total",
	);
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await expect.element(card.getByText("10 requests", { exact: true })).toBeVisible();
});

test("one request is written in the singular", async () => {
	await renderControls(requestCounts({ "us-ny-1": [1] }), "&view=metrics&range=1h&requests=Total");
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await expect.element(card.getByText("1 request", { exact: true }).first()).toBeVisible();
	await expect.element(card.getByText("1 requests", { exact: true })).not.toBeInTheDocument();
});

test("every y-axis label stays on one line and a count axis shows bare numbers", async () => {
	const unitByMetric: Record<string, number> = {
		"k8s.pod.memory.working_set": 400 * 1048576,
		"k8s.pod.network.io": 2_500_000,
		"cluster.upstream_rq_time": 1800,
	};
	const api = controlsApi().on(ObservabilityService, {
		queryMetrics: (req) => {
			const scale = unitByMetric[req.params!.metricName] ?? 1;
			const count = req.params!.aggregation === "increase" ? 60 : 1;
			return {
				series: [
					{
						resourceId: pilot.id,
						labels: { "loco.region": "us-ny-1" },
						points: [4, 1, 1].map((v, i) => ({ timestamp: stamp((3 - i) * 20 * 60_000), value: v * scale * count })),
					},
				],
			};
		},
	});
	await renderControls(api, `&view=metrics&range=1h&q=${encodeURIComponent("resource:controls-pilot")}`);
	const wrapsOrClips = (label: SVGTextElement) => {
		const box = label.getBoundingClientRect();
		return box.height > 16 || box.left < label.ownerSVGElement!.getBoundingClientRect().left;
	};
	const tickLabels = () => [...document.querySelectorAll(".recharts-yAxis-tick-labels text")] as SVGTextElement[];
	await expect.poll(() => tickLabels().length).toBeGreaterThan(10);
	expect(tickLabels().filter(wrapsOrClips)).toEqual([]);
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await card.getByRole("button", { name: "Total", exact: true }).click();
	await expect.element(card.getByText("360 requests", { exact: true })).toBeVisible();
	const requestTicks = () =>
		[...card.element().querySelectorAll(".recharts-yAxis-tick-labels text")].map((label) => label.textContent.trim());
	await expect.poll(requestTicks).toEqual(["0", "100", "200", "300"]);
	await card.getByRole("button", { name: "5xx", exact: true }).click();
	await expect.poll(() => tickLabels().filter(wrapsOrClips)).toEqual([]);
});

test("a metrics error stays visible while the minute refresh is pending", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const api = controlsApi();
		const held = api.hold<{ series: [] }>();
		let pending = false;
		api.on(ObservabilityService, {
			queryMetrics: async () => {
				if (pending) return await held.response;
				throw new ConnectError("boom", Code.Internal);
			},
		});
		await renderControls(api, "&view=metrics&range=1h");
		const alert = page.getByRole("alert").filter({ hasText: "Couldn’t load metrics" });
		await expect.element(alert).toBeVisible();
		await expect.element(page.getByRole("alert")).toHaveLength(1);
		pending = true;
		const before = api.requests(ObservabilityService, "queryMetrics").length;
		await vi.advanceTimersByTimeAsync(60_000);
		await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBeGreaterThan(before);
		await expect.element(alert).toBeVisible();
	} finally {
		vi.useRealTimers();
	}
});
