import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ClusterNodes } from "@/pages/system/ClusterNodes";
import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

const clusterId = "00000000-0000-4000-8000-000000000001";

test.each([true, false])("node usage survives node search with reservation sample %s", async (hasSample) => {
	const now = Date.now();
	const node = { name: "node-a", ready: true, cpuMillicoresAllocatable: 4000n };
	const api = systemApi()
		.on(ClusterAdminService, {
			listClusterNodes: (request) => ({
				nodes: request.query === "missing" ? [] : [node],
				totalCount: 1,
				sample: hasSample ? { id: "sample:1" } : undefined,
			}),
			getNodeAllocations: () => ({ node, sample: { id: "sample:1" } }),
		})
		.on(ObservabilityService, {
			queryMetrics: () => ({ series: [{ points: [{ timestamp: timestampFromMs(now - 60_000), value: 1 }] }] }),
		});
	await renderConsole(<ClusterNodes clusterId={clusterId} />, { api, route: `/system/clusters/${clusterId}` });
	await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBe(6);
	const cpu = api
		.requests(ObservabilityService, "queryMetrics")
		.filter((request) => request.metricName.includes("cpu"));
	expect(cpu.map((request) => request.metricName).toSorted()).toEqual([
		"k8s.node.allocatable_cpu",
		"k8s.node.cpu.usage",
		"loco_pod_cpu_request_cores",
	]);
	for (const request of cpu) expect(request.sumPods).toBe(true);
	await page.getByRole("button", { name: /Past hour/ }).click();
	await page.getByRole("button", { name: /Past 4 hours/ }).click();
	await expect
		.poll(() => {
			const request = api.requests(ObservabilityService, "queryMetrics").at(-1);
			return Number(request?.endTime?.seconds ?? 0n) - Number(request?.startTime?.seconds ?? 0n);
		})
		.toBe(4 * 3600);
	await page.getByRole("row", { name: "Inspect node-a", exact: true }).click();
	await page.getByRole("textbox", { name: "Find a node", exact: true }).fill("missing");
	await expect.poll(() => api.requests(ClusterAdminService, "listClusterNodes").at(-1)?.query).toBe("missing");
	await expect.element(page.getByRole("button", { name: /Past 4 hours/ })).toBeVisible();
	await expect.element(page.getByLabelText("Usage for node-a")).toBeVisible();
	await expect.element(page.getByText("No nodes match", { exact: true })).toBeVisible();
	expect(api.requests(ClusterAdminService, "getNodeAllocations").length > 0).toBe(hasSample);
});
