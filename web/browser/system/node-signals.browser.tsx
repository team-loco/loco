import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { ClusterNodes } from "@/pages/system/ClusterNodes";
import { tsMs } from "@/lib/time";
import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

const clusterId = "00000000-0000-4000-8000-000000000001";

test.each([true, false])("node usage survives node search with reservation sample %s", async (hasSample) => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	const now = Date.now();
	const node = {
		name: "node-a",
		ready: true,
		cpuMillicoresAllocatable: 4000n,
	};
	let holdRefresh = false;
	const api = systemApi();
	const reading = (value: number) => ({
		series: [{ points: [{ timestamp: timestampFromMs(now - 60_000), value }] }],
	});
	const response = reading(1);
	const refreshed = api.hold<typeof response>();
	let staleReplies = 0;
	api
		.on(ClusterAdminService, {
			listClusterNodes: (request) => ({
				nodes: request.query === "missing" ? [] : [node],
				totalCount: 1,
				sample: hasSample ? { id: "sample:1" } : undefined,
			}),
			getNodeAllocations: () => ({ node, sample: { id: "sample:1" } }),
		})
		.on(ObservabilityAdminService, {
			queryMetrics: async (request) => {
				const span = Number(request.params!.endTime!.seconds - request.params!.startTime!.seconds);
				if (span === 4 * 3600) return reading(3);
				if (!holdRefresh) return response;
				const stale = await refreshed.response;
				staleReplies++;
				return stale;
			},
		});
	await renderConsole(<ClusterNodes clusterId={clusterId} />, {
		api,
		route: `/system/clusters/${clusterId}`,
	});
	await page.getByRole("row", { name: "Inspect node-a", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBe(6);
	const assertSharedWindow = () => {
		const requests = api.requests(ObservabilityAdminService, "queryMetrics").slice(-6);
		expect(requests).toHaveLength(6);
		expect(
			new Set(
				requests.map((request) =>
					JSON.stringify([request.params!.startTime, request.params!.endTime], (_, value: unknown) =>
						typeof value === "bigint" ? value.toString() : value,
					),
				),
			).size,
		).toBe(1);
	};
	assertSharedWindow();
	const previousEnd = api.requests(ObservabilityAdminService, "queryMetrics").at(-1)?.params?.endTime;
	holdRefresh = true;
	await vi.advanceTimersByTimeAsync(60_000);
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBeGreaterThanOrEqual(12);
	assertSharedWindow();
	expect(api.requests(ObservabilityAdminService, "queryMetrics").at(-1)?.params?.endTime).not.toEqual(previousEnd);
	await expect.poll(() => document.querySelectorAll(".recharts-line-dot").length).toBe(6);
	const cpu = api
		.requests(ObservabilityAdminService, "queryMetrics")
		.slice(-6)
		.filter((request) => request.params!.metricName.includes("cpu"));
	expect(cpu.map((request) => request.params!.metricName).toSorted()).toEqual([
		"k8s.node.allocatable_cpu",
		"k8s.node.cpu.usage",
		"loco_pod_cpu_request_cores",
	]);
	for (const request of cpu) expect(request.params!.sumPods).toBe(true);
	await page.getByRole("button", { name: /Past hour/ }).click();
	await page.getByRole("button", { name: /Past 4 hours/ }).click();
	await expect
		.poll(() => {
			const request = api.requests(ObservabilityAdminService, "queryMetrics").at(-1);
			return Number(request?.params?.endTime?.seconds ?? 0n) - Number(request?.params?.startTime?.seconds ?? 0n);
		})
		.toBe(4 * 3600);
	const cpuAxisMax = () => {
		const labels = document.querySelector('[data-slot="node-runtime-signal"]')?.querySelectorAll("svg text") ?? [];
		const ticks = [...labels].map((label) => label.textContent).filter((text) => text.endsWith(" vCPU"));
		return Math.max(...ticks.map((text) => Number.parseFloat(text)));
	};
	await expect.poll(cpuAxisMax).toBe(3);
	refreshed.release(reading(40));
	await expect.poll(() => staleReplies).toBe(6);
	await new Promise((resolve) => setTimeout(resolve, 100));
	expect(cpuAxisMax()).toBe(3);
	await page.getByRole("textbox", { name: "Find a node", exact: true }).fill("missing");
	await expect.poll(() => api.requests(ClusterAdminService, "listClusterNodes").at(-1)?.query).toBe("missing");
	await expect.element(page.getByRole("button", { name: /Past 4 hours/ })).toBeVisible();
	await expect.element(page.getByLabelText("Usage for node-a")).toBeVisible();
	await expect.element(page.getByText("No nodes match", { exact: true })).toBeVisible();
	expect(api.requests(ClusterAdminService, "getNodeAllocations").length > 0).toBe(hasSample);
});

test("a slow initial metric restarts with the shared window on the next minute", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	const api = systemApi();
	const initial = api.hold<void>();
	let first = true;
	api.on(ClusterAdminService, {
		listClusterNodes: () => ({
			nodes: [{ name: "node-a", ready: true, cpuMillicoresAllocatable: 4000n }],
			totalCount: 1,
		}),
	});
	api.on(ObservabilityAdminService, {
		queryMetrics: async (request) => {
			if (request.params!.metricName === "k8s.node.cpu.usage" && first) {
				first = false;
				await initial.response;
			}
			return {
				series: [{ points: [{ timestamp: request.params!.endTime, value: 1 }] }],
			};
		},
	});
	await renderConsole(<ClusterNodes clusterId={clusterId} />, {
		api,
		route: `/system/clusters/${clusterId}`,
	});
	await page.getByRole("row", { name: "Inspect node-a", exact: true }).click();
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBe(6);
	const initialEnd = tsMs(api.requests(ObservabilityAdminService, "queryMetrics")[0]?.params?.endTime);
	await vi.advanceTimersByTimeAsync(60_000);
	await expect
		.poll(
			() =>
				api
					.requests(ObservabilityAdminService, "queryMetrics")
					.filter((r) => r.params!.metricName === "k8s.node.cpu.usage").length,
		)
		.toBe(2);
	const current = api.requests(ObservabilityAdminService, "queryMetrics").slice(-6);
	expect(current).toHaveLength(6);
	for (const request of current) expect(tsMs(request.params!.endTime)).toBe(initialEnd + 60_000);
	await expect.poll(() => document.querySelectorAll(".recharts-line-dot").length).toBe(6);
	initial.release();
});
