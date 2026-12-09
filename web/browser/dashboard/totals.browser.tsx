import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService, DeploymentMode } from "@gen/loco/config/v1/config_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const ranges = () => page.getByRole("group", { name: "Time range", exact: true });
const rangeLabels = () =>
	ranges()
		.getByRole("button")
		.elements()
		.map((element) => element.textContent);
const allocated = () => page.getByRole("group", { name: /^Allocated: / });
const allocation = {
	cpuMillicores: 8000n,
	memoryBytes: 8n * 1024n ** 3n,
	resourceCount: 8,
	resources: ["one", "two", "three", "four", "five"].map((name) => ({
		resourceId: `res-${name}`,
		name,
		cpuMillicores: 1000n,
		memoryBytes: 1024n ** 3n,
	})),
};
function apiForDays(metricDays = 30, logDays = metricDays) {
	return dashboardApi()
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					effectiveRetention: { metricDays, logDays },
				},
			}),
		})
		.on(ResourceService, { getEnvironmentAllocation: () => allocation });
}

test("summary help and ranges work, keyboard focus reveals the remaining allocation link", async () => {
	const { api, router, queryClient } = await setup("dashboard", desktop, apiForDays());
	await expect.element(allocated()).toMatchTextContent("GiB memory");
	expect(api.requests(ResourceService, "getEnvironmentAllocation")).toMatchObject([
		{ workspaceId: "wks-1", environmentId: "env-1" },
	]);
	for (const label of ["Requests", "Errors", "Bandwidth out"]) {
		const info = page.getByRole("button", {
			name: `About ${label}`,
			exact: true,
		});
		await info.click();
		const dialog = page.getByRole("dialog", {
			name: `About ${label}`,
			exact: true,
		});
		await expect.element(dialog).toBeVisible();
		await userEvent.keyboard("{Escape}");
		await expect.element(dialog).not.toBeInTheDocument();
	}
	await expect.poll(rangeLabels).toEqual(["24h", "7d", "30d"]);
	await expect
		.poll(() =>
			api
				.requests(DeploymentService, "queryDeploymentBuckets")
				.some((r) => r.bucketCount === 12 && r.maxResourceNames === 3),
		)
		.toBe(true);
	await ranges().getByRole("button", { name: "30d", exact: true }).click();
	await expect
		.poll(() => api.requests(DeploymentService, "queryDeploymentBuckets").some((r) => r.bucketCount === 10))
		.toBe(true);
	expect(new URLSearchParams(router.state.location.search).get("range")).toBe("30d");
	allocated().element().focus();
	const more = allocated().getByRole("link", { name: /^3 more/ });
	await expect.element(more).toBeVisible();
	await expect.element(more).toHaveAttribute("href", "/org/org-1/wks/wks-1/resources?env=production");
	await expect.poll(() => queryClient.isFetching()).toBe(0);
	expect(api.requests(ConfigService, "getConfig").length).toBeGreaterThan(0);
	await expect.element(page.getByLabelText("Spend: not available yet")).not.toBeInTheDocument();
	// Clicking proves the link is reachable; toBeVisible ignores clipping.
	await more.click();
	expect(router.state.location.pathname).toMatch(/\/resources$/);
	expect(new URLSearchParams(router.state.location.search).get("sort")).toBeNull();
});

test("metrics diagnostics include the request ID and metrics and allocation retry independently", async () => {
	let metricsFailed = true;
	let allocationFailed = true;
	const requestId = "00000000-0000-4000-8000-000000000009";
	const api = apiForDays()
		.on(ObservabilityService, {
			queryMetrics: () => {
				if (metricsFailed)
					throw new ConnectError("metrics store down", Code.Internal, {
						"x-loco-request-id": requestId,
					});
				return { series: [] };
			},
		})
		.on(ResourceService, {
			getEnvironmentAllocation: () => {
				if (allocationFailed) throw new ConnectError("boom", Code.Internal);
				return allocation;
			},
		});
	await setup("dashboard", desktop, api);
	const metrics = page.getByRole("alert").filter({ hasText: "Couldn’t load metrics" });
	const unallocated = page.getByRole("alert").filter({ hasText: "Couldn’t load allocation" });
	await expect.element(metrics).toMatchTextContent("Requests, errors and bandwidth are missing");
	await expect.element(metrics.getByTitle("Copy request ID", { exact: true })).toHaveTextContent(requestId);
	await expect.element(unallocated).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Allocated: unavailable", exact: true })).toBeVisible();
	metricsFailed = false;
	await metrics.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(metrics).not.toBeInTheDocument();
	await expect.element(unallocated).toBeVisible();
	allocationFailed = false;
	await unallocated.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(unallocated).not.toBeInTheDocument();
	await expect.element(allocated()).toMatchTextContent("GiB memory");
});

for (const [days, requested, available] of [
	[7, "30d", ["24h", "7d"]],
	[1, "7d", ["24h"]],
] as const) {
	test(`${String(days)}-day retention removes an invalid range and uses the permitted metric interval`, async () => {
		const { api, router } = await setup("dashboard", desktop, apiForDays(days), `?env=production&range=${requested}`);
		await expect.poll(rangeLabels).toEqual([...available]);
		await expect.poll(() => new URLSearchParams(router.state.location.search).has("range")).toBe(false);
		await expect
			.element(ranges().getByRole("button", { name: "24h", exact: true }))
			.toHaveAttribute("aria-pressed", "true");
		await expect
			.poll(() => api.requests(ObservabilityService, "queryMetrics").some((r) => r.params!.intervalSeconds === 1440))
			.toBe(true);
		if (days === 7) {
			await ranges().getByRole("button", { name: "7d", exact: true }).click();
			await expect
				.poll(() => api.requests(ObservabilityService, "queryMetrics").some((r) => r.params!.intervalSeconds === 10080))
				.toBe(true);
			expect(new URLSearchParams(router.state.location.search).get("range")).toBe("7d");
		}
	});
}

test("traffic ranges respect shorter request-log retention", async () => {
	const { api } = await setup("dashboard", desktop, apiForDays(30, 1), "?env=production&range=30d");
	await expect.poll(rangeLabels).toEqual(["24h"]);
	await expect.poll(() => api.requests(ObservabilityService, "queryRequestMetrics").length).toBeGreaterThan(0);
	expect(
		api
			.requests(ObservabilityService, "queryRequestMetrics")
			.every((request) => Number(request.endTime!.seconds - request.startTime!.seconds) <= 86400),
	).toBe(true);
});

test("traffic skips a prior comparison whose window is only partly retained", async () => {
	const api = apiForDays(30, 10).on(ObservabilityService, {
		queryRequestMetrics: (request) => ({
			buckets: [
				{
					resourceId: "res-0",
					requests: 3n,
					timestamp: timestampFromMs(
						(Math.floor(Number(request.endTime!.seconds) / request.intervalSeconds) - 1) *
							request.intervalSeconds *
							1000,
					),
				},
			],
		}),
	});
	await setup("dashboard", desktop, api, "?env=production&range=7d");
	const card = page.getByRole("group", { name: "Requests: 3", exact: true });
	await expect.element(card).toBeVisible();
	expect(card.element().querySelector('[data-slot="stat-value"]')!.nextElementSibling!.textContent).toBe("");
	const oldestFullWindow = Date.now() - 8 * 86400_000;
	expect(
		api
			.requests(ObservabilityService, "queryRequestMetrics")
			.every((request) => Number(request.startTime!.seconds) * 1000 > oldestFullWindow),
	).toBe(true);
});

test("Spend waits for hosted configuration", async () => {
	const api = apiForDays();
	const config = api.hold<{ deploymentMode: DeploymentMode }>();
	api.on(ConfigService, { getConfig: async () => await config.response });
	await setup("dashboard", desktop, api);
	await expect.element(allocated()).toMatchTextContent("GiB memory");
	await expect.element(page.getByLabelText("Spend: not available yet")).not.toBeInTheDocument();
	config.release({ deploymentMode: DeploymentMode.MULTI_TENANT });
	await expect.element(page.getByLabelText("Spend: not available yet")).toMatchTextContent("soon");
});
