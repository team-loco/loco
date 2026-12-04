import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ClusterAdminService, ClusterRole } from "@gen/loco/cluster/v1/cluster_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { SystemClusters } from "@/pages/system/Clusters";
import { ClusterNodes } from "@/pages/system/ClusterNodes";

import { FakeApi, renderConsole } from "../fixture";

const GIB = 1024n ** 3n;

function baseApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "user-admin", name: "Admin" } }),
		})
		.on(TokenService, {
			getScopes: () => ({
				scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }],
			}),
		})
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(ConfigService, { getConfig: () => ({ apiVersion: "v1.0.0" }) });
}

test("each cluster row shows its own CPU, memory and pod slot usage", async () => {
	await page.viewport(1280, 900);
	const now = BigInt(Math.floor(Date.now() / 1000));
	const capacity = (cpu: bigint, memory: bigint, pods: number) => ({
		cpuMillicoresAllocatable: 8000n,
		cpuMillicoresRequested: cpu,
		memoryBytesAllocatable: 16n * GIB,
		memoryBytesRequested: memory * GIB,
		podsAllocatable: 110,
		podsAssigned: pods,
		reportedAt: { seconds: now, nanos: 0 },
	});
	const api = baseApi().on(ClusterAdminService, {
		listClusters: () => ({
			clusters: [
				{
					id: "c1",
					name: "us-ca-1",
					region: "us-ca-1",
					isActive: true,
					role: ClusterRole.APPS,
					capacity: capacity(2000n, 4n, 12),
				},
				{
					id: "c2",
					name: "us-ca-2",
					region: "us-ca-1",
					isActive: true,
					role: ClusterRole.APPS,
					capacity: capacity(7000n, 12n, 90),
				},
			],
		}),
	});
	await renderConsole(
		<Routes>
			<Route path="clusters" element={<SystemClusters />} />
		</Routes>,
		{ api, route: "/system/clusters", path: "/system/*" },
	);
	const first = page.getByRole("row", { name: "Open us-ca-1", exact: true });
	await expect.element(first.getByText("2 vCPU / 8 vCPU")).toBeVisible();
	await expect.element(first.getByText("4 GiB / 16 GiB")).toBeVisible();
	await expect.element(first.getByText("12 / 110")).toBeVisible();
	const second = page.getByRole("row", { name: "Open us-ca-2", exact: true });
	await expect.element(second.getByText("7 vCPU / 8 vCPU")).toBeVisible();
	await expect.element(second.getByText("90 / 110")).toBeVisible();
});

test("a small treemap cell shows its workload name", async () => {
	await page.viewport(1280, 900);
	const api = baseApi().on(ClusterAdminService, {
		listClusterNodes: () => ({
			totalCount: 1,
			sample: { id: "source:1000", stale: false },
			nodes: [{ name: "node-a", ready: true, cpuMillicoresAllocatable: 100000n }],
		}),
		getNodeAllocations: () => ({
			sample: { id: "source:1000", stale: false },
			node: {
				name: "node-a",
				ready: true,
				cpuMillicoresAllocatable: 100000n,
				cpuMillicoresRequested: 60000n,
				memoryBytesAllocatable: 100000n,
				memoryBytesRequested: 60000n,
			},
			top: [
				{
					id: "w1",
					name: "product-catalog",
					kind: "namespace",
					workspaceId: "w",
					cpuMillicores: 50000n,
					memoryBytes: 50000n,
				},
				{
					id: "w2",
					name: "cart",
					kind: "namespace",
					workspaceId: "w",
					cpuMillicores: 6000n,
					memoryBytes: 6000n,
				},
			],
			remainder: {
				id: "other",
				name: "4 other",
				kind: "other",
				cpuMillicores: 4000n,
				memoryBytes: 4000n,
			},
		}),
	});
	await renderConsole(<ClusterNodes clusterId="c1" />, {
		api,
		route: "/system/clusters/c1",
		path: "/system/clusters/c1",
	});
	const tile = page.getByRole("button", { name: /^Inspect cart:/ });
	const name = tile.getByText("cart", { exact: true });
	await expect.element(name).toBeVisible();
});

test("a short wide treemap tile shows its whole name or none of it", async () => {
	await page.viewport(1280, 900);
	const sample = { id: "source:1000", stale: false };
	const namespace = (id: string, cpuMillicores: bigint) => ({
		id,
		name: id,
		kind: "namespace",
		workspaceId: id,
		cpuMillicores,
	});
	const api = baseApi().on(ClusterAdminService, {
		listClusterNodes: () => ({ totalCount: 1, sample, nodes: [{ name: "node-a", ready: true }] }),
		getNodeAllocations: () => ({
			sample,
			node: { name: "node-a", ready: true },
			top: [namespace("catalog", 70000n), namespace("cart", 27000n), namespace("default", 3000n)],
		}),
	});
	await renderConsole(<ClusterNodes clusterId="c1" />, {
		api,
		route: "/system/clusters/c1",
		path: "/system/clusters/c1",
	});
	await expect.poll(() => document.querySelector('[data-slot="allocation-treemap"]')?.children.length).toBe(3);
	const tile = page.getByRole("button", { name: /^Inspect default:/ }).element();
	const name = tile.querySelector<HTMLElement>(":scope > span > span:first-child")!;
	const root = document.documentElement;
	const before = root.style.fontSize;
	const shown = () => getComputedStyle(name).display !== "none";
	const clipped = () =>
		name.getBoundingClientRect().height < Number.parseFloat(getComputedStyle(name).lineHeight) - 0.1;
	try {
		for (const fontSize of ["16px", "20px"]) {
			root.style.fontSize = fontSize;
			expect(tile.getBoundingClientRect().height, fontSize).toBeLessThan(30);
			expect(shown() && clipped(), fontSize).toBe(false);
		}
		root.style.fontSize = "16px";
		expect(shown()).toBe(true);
	} finally {
		root.style.fontSize = before;
	}
});

test("a workspace's namespace drills into its resources from the cluster allocation view", async () => {
	await page.viewport(1280, 900);
	const sample = { id: "source:1000", stale: false };
	const node = { name: "node-a", ready: true };
	const namespaces = [
		{
			id: "env-a",
			name: "env-a",
			kind: "namespace",
			workspaceId: "w1",
			workspaceName: "checkout",
			cpuMillicores: 2000n,
		},
		{ id: "kube-system", name: "kube-system", kind: "namespace", cpuMillicores: 1000n },
	];
	const unassigned = { id: "", name: "No resource", kind: "resource", workspaceId: "w1", cpuMillicores: 500n };
	const api = baseApi().on(ClusterAdminService, {
		listClusterNodes: () => ({ totalCount: 1, sample, nodes: [node] }),
		getNodeAllocations: ({ workspaceId, node: selectedNode }) =>
			workspaceId === ""
				? { sample, node: { ...node, name: selectedNode }, top: namespaces, consumers: namespaces, totalCount: 2 }
				: {
						sample,
						node: { ...node, name: selectedNode },
						workspaceId,
						top: [unassigned],
						consumers: [unassigned],
						totalCount: 1,
					},
	});
	await renderConsole(<ClusterNodes clusterId="c1" />, {
		api,
		route: "/system/clusters/c1",
		path: "/system/clusters/c1",
	});
	await expect.element(page.getByRole("heading", { name: "All nodes", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Inspect kube-system:/ })).toBeVisible();
	const table = page.getByRole("table", { name: "Reservations", exact: true });
	await expect.element(table.getByRole("button", { name: "env-a", exact: true })).toBeVisible();
	await expect.element(table.getByRole("cell", { name: "checkout", exact: true })).toBeVisible();
	const workspaceHeader = table.getByRole("columnheader", { name: "Workspace", exact: true });
	await expect.element(workspaceHeader).toBeVisible();
	// Name, Organization, then Workspace.
	const kubeSystem = table.getByRole("row").filter({ hasText: "kube-system" });
	await expect.element(kubeSystem.getByRole("cell").nth(2)).toHaveTextContent("—");
	await page.getByRole("button", { name: /^Inspect env-a:/ }).click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.workspaceId).toBe("w1");
	await expect.element(workspaceHeader).not.toBeInTheDocument();
	expect(new URLSearchParams(location.search).get("workspace")).toBe("w1");
	await expect.element(page.getByLabelText(/^No resource:/)).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Inspect No resource:/ })).not.toBeInTheDocument();
});
