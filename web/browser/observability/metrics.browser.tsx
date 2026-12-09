import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { controlsApi, pilot, points, renderControls, resources, stamp, regions } from "./controls-fixture";
const curves = (name = "CPU over time") =>
	document.querySelector(`[aria-label="${name}"]`)!.querySelectorAll(".recharts-line");
function regionalApi() {
	return controlsApi().on(ObservabilityService, {
		queryMetrics: (req) => ({
			series: (req.params!.combineResources ? [""] : req.scope!.resourceIds).flatMap((resourceId) =>
				(req.params!.regions.length ? req.params!.regions : regions).flatMap((region) =>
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
	expect(api.requests(ObservabilityService, "queryRequestMetrics").some((req) => req.groupByPath)).toBe(false);
	const byPath = page.getByRole("button", { name: "By path", exact: true });
	await expect.element(byPath).toHaveAttribute("aria-pressed", "false");
	await byPath.click();
	await expect.element(byPath).toHaveAttribute("aria-pressed", "true");
	await expect.element(page.getByText("/products/123 · us-ca-1", { exact: true })).toBeVisible();
	expect(api.requests(ObservabilityService, "queryRequestMetrics").at(-1)).toMatchObject({
		scope: { resourceIds: [pilot.id] },
		groupByPath: true,
		regions: ["us-ca-1"],
	});
	const filter = page.getByRole("combobox", { name: "Filter paths", exact: true });
	expect(document.querySelector("#metric-paths option")?.getAttribute("value")).toBe("/products/123");
	await expect.element(page.getByRole("button", { name: "Clear search", exact: true })).not.toBeInTheDocument();
	await filter.fill("broad");
	await page.getByRole("button", { name: "Apply", exact: true }).click();
	await expect.element(page.getByRole("alert").filter({ hasText: "Path breakdown is too broad." })).toBeVisible();
	await filter.fill("products");
	await page.getByRole("button", { name: "Apply", exact: true }).click();
	await expect.element(page.getByText("/products/123 · us-ca-1", { exact: true })).toBeVisible();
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
	["controls-alpha", false],
	["controls-alpha resource:controls-zeta", false],
	["controls-alpha resource:controls-pilot", true],
] as const) {
	test(`metric traffic visibility resolves selected resource networking for ${selection}`, async () => {
		const api = regionalApi();
		const held = api.hold<{ resource: typeof pilot }>();
		let pending = selection === "controls-alpha";
		api.on(ResourceService, {
			getResource: async (req) => {
				if (pending) return await held.response;
				return { resource: resources.find((r) => req.key.case === "slugKey" && r.slug === req.key.value.slug) };
			},
		});
		await renderControls(api, `&view=metrics&q=${encodeURIComponent("resource:" + selection)}`);
		await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).toBeVisible();
		if (pending) {
			await expect.element(page.getByRole("heading", { name: "Traffic", exact: true })).toBeVisible();
			pending = false;
			held.release({ resource: resources[1]! });
		}
		await expect.poll(() => curves().length).toBe(selection.includes(" resource:") ? 8 : 4);
		const heading = page.getByRole("heading", { name: "Traffic", exact: true });
		if (traffic) await expect.element(heading).toBeVisible();
		else await expect.element(heading).not.toBeInTheDocument();
	});
}

test("failed selected-resource lookup keeps traffic diagnostics visible", async () => {
	const api = regionalApi().on(ResourceService, {
		getResource: () => {
			throw new ConnectError("Resource query failed", Code.Unavailable);
		},
	});
	await renderControls(api, `&view=metrics&q=${encodeURIComponent("resource:controls-alpha resource:controls-pilot")}`);
	await expect.element(page.getByRole("alert").filter({ hasText: "Resource query failed" })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Traffic", exact: true })).toBeVisible();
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

test("request totals use event counts while rates divide the same bucket counts by time", async () => {
	const end = Math.floor(Date.now() / 60_000) * 60_000;
	const timestamp = timestampFromMs(end - 60_000);
	const api = controlsApi().on(ObservabilityService, {
		queryMetrics: () => ({ series: [{ resourceId: pilot.id, points: [{ timestamp, value: 0.044 }] }] }),
		queryRequestMetrics: () => ({
			buckets: [{ resourceId: pilot.id, region: "us-ca-1", timestamp, requests: 3n, serverErrors: 1n }],
		}),
	});
	await renderControls(api, `&view=metrics&from=${String(end - 3_600_000)}&to=${String(end)}`);
	const card = page.getByRole("region", { name: "Requests", exact: true });
	await card.getByRole("button", { name: "Total", exact: true }).click();
	const value = () => card.element().querySelector(":scope > div.font-mono")?.textContent;
	await expect.poll(value).toBe("3 requests");
	await card.getByRole("button", { name: "Rate", exact: true }).click();
	await expect.poll(value).toBe("0.05req/s");
	expect(
		api
			.requests(ObservabilityService, "queryMetrics")
			.some((req) => req.params!.metricName === "cluster.upstream_rq_completed"),
	).toBe(false);
	await card.getByRole("button", { name: "5xx", exact: true }).click();
	await expect
		.element(
			page.getByRole("region", { name: "Server errors", exact: true }).getByText("33.33%", { exact: true }).first(),
		)
		.toBeVisible();
});

test("workspace metrics cap the requested window to shorter request-log retention", async () => {
	const api = controlsApi().on(WorkspaceService, {
		getWorkspace: () => ({
			workspace: { id: "ws-1", effectiveRetention: { logDays: 1, metricDays: 30, traceDays: 1 } },
		}),
	});
	await renderControls(api, "&view=metrics&range=7d");
	await expect.poll(() => api.requests(ObservabilityService, "queryRequestMetrics").length).toBeGreaterThan(0);
	expect(
		api
			.requests(ObservabilityService, "queryRequestMetrics")
			.every((request) => Number(request.endTime!.seconds - request.startTime!.seconds) === 86400),
	).toBe(true);
});

test("a metrics error stays visible while the minute refresh is pending", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const api = controlsApi();
		const held = api.hold<{ series: [] }>();
		const heldRequests = api.hold<{ buckets: [] }>();
		let pending = false;
		api.on(ObservabilityService, {
			queryRequestMetrics: async () => {
				if (pending) return await heldRequests.response;
				throw new ConnectError("boom", Code.Internal);
			},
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
