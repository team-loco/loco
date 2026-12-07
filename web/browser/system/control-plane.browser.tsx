import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { MetricGroup } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { SystemClusters } from "@/pages/system/Clusters";
import { SystemControlPlane } from "@/pages/system/ControlPlane";

import { FakeApi, renderConsole } from "../fixture";

const workerId = "0b6f8d8e-8c1a-4f8e-9a51-3d2f1f9b7c10";

async function setup(route: string, telemetry: "fresh" | "stale" | "none") {
	await page.viewport(1280, 900);
	const now = Date.now();
	const stamp = (seconds: number) => timestampFromMs(now - seconds * 1000);
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-admin", name: "Admin" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(ConfigService, { getConfig: () => ({ apiVersion: "v1.0.0" }) })
		.on(ClusterAdminService, {
			listClusters: () => ({
				clusters: [{ id: workerId, name: "us-ca-1", region: "us-ca-1", isActive: true, lastHeartbeat: stamp(10) }],
			}),
			listTelemetryFreshness: (request) => ({
				clusters: [
					{
						clusterId: "control-plane",
						...(telemetry === "none" ? {} : { lastReceivedAt: stamp(telemetry === "stale" ? 3600 : 30) }),
						stale: telemetry === "stale",
					},
				].filter((c) => request.clusterId === "" || c.clusterId === request.clusterId),
			}),
			listClusterNodes: () => ({
				totalCount: 1,
				nodes: [{ name: "cp-node-1", ready: true, cpuMillicoresAllocatable: 4000n }],
			}),
		})
		.on(ObservabilityAdminService, {
			queryMetrics: (request) => {
				const points = [
					{ timestamp: stamp(900), value: 2 },
					{ timestamp: stamp(300), value: 3 },
				];
				const labels: Record<string, string> = { "loco.cluster.id": "control-plane" };
				if (request.groupBy === MetricGroup.POD) labels["k8s.pod.name"] = "pod-0";
				return { series: [{ labels, points }] };
			},
		});
	return await renderConsole(
		<Routes>
			<Route path="clusters" element={<SystemClusters />} />
			<Route path="clusters/control-plane" element={<SystemControlPlane />} />
		</Routes>,
		{ api, route, path: "/system/*" },
	);
}

test("the cluster list opens the control plane's read-only page, built from its own telemetry", async () => {
	const { api, router } = await setup("/system/clusters", "fresh");
	await expect.element(page.getByRole("link", { name: /^Control plane/ })).toBeVisible();
	await expect.element(page.getByText("us-ca-1", { exact: true }).first()).toBeVisible();
	await page.getByRole("link", { name: /^Control plane/ }).click();
	expect(router.state.location.pathname).toBe("/system/clusters/control-plane");

	await expect.element(page.getByRole("heading", { level: 1, name: "Control plane" })).toBeVisible();
	await page.getByRole("row", { name: "Inspect cp-node-1", exact: true }).click();
	await expect.element(page.getByText("Ready", { exact: true })).toBeVisible();
	expect(api.requests(ClusterAdminService, "listClusterNodes")[0]?.clusterId).toBe("control-plane");
	await expect.element(page.getByRole("group", { name: "Node allocation metric" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("columnheader", { name: "CPU", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText(/^No telemetry since/)).not.toBeInTheDocument();
	expect(api.requests(ClusterAdminService, "getNodeAllocations")).toHaveLength(0);
	for (const name of ["API", "Observability proxy", "Dashboard", "Collectors"])
		await expect.element(page.getByRole("heading", { name, exact: true })).toBeVisible();
	await expect.element(page.getByRole("region", { name: "CPU vs limit", exact: true })).toHaveLength(3);
	await expect.element(page.getByRole("region", { name: "Memory vs limit", exact: true })).toHaveLength(3);
	await expect.element(page.getByRole("region", { name: "Restarts", exact: true })).toHaveLength(3);
	await expect.element(page.getByRole("region", { name: "Collector queue fill", exact: true })).toBeVisible();

	const metrics = api.requests(ObservabilityAdminService, "queryMetrics");
	await expect
		.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").map((request) => request.params!.metricName))
		.toEqual(
			expect.arrayContaining([
				"k8s.pod.cpu.usage",
				"k8s.pod.memory.limit.current",
				"k8s.container.restarts",
				"otelcol_exporter_queue_size",
				"otelcol_exporter_queue_capacity",
				"k8s.node.cpu.usage",
			]),
		);
	for (const request of metrics) expect(request.params!.attributes["cluster"]).toBe("control-plane");
	for (const name of ["Pause", "Remove", "Issue join token"])
		await expect.element(page.getByRole("button", { name, exact: true })).not.toBeInTheDocument();
});

test("the control plane page says platform telemetry is off and reads no metrics when Loco stores none", async () => {
	const { api } = await setup("/system/clusters/control-plane", "none");
	await expect.element(page.getByText("Platform telemetry is off", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Nodes", exact: true })).not.toBeInTheDocument();
	expect(api.requests(ClusterAdminService, "listClusterNodes")).toHaveLength(0);
	expect(api.requests(ObservabilityAdminService, "queryMetrics")).toHaveLength(0);
});

test("the control plane page keeps its charts under a notice when its telemetry stopped", async () => {
	const { api } = await setup("/system/clusters/control-plane", "stale");
	await expect.element(page.getByRole("note").getByText(/^No telemetry since/)).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Nodes", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBeGreaterThan(0);
});

test("a cluster filter hides the control plane entry", async () => {
	await setup("/system/clusters?q=us-ca", "fresh");
	await expect.element(page.getByText("us-ca-1", { exact: true }).first()).toBeVisible();
	await expect.element(page.getByRole("link", { name: /^Control plane/ })).not.toBeInTheDocument();
});
