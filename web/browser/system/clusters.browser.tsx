import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { StorageAdminService } from "@gen/loco/admin/v1/storage_pb";
import { ClusterAdminService, ClusterSchema, ClusterRole, NodeCapacitySchema } from "@gen/loco/cluster/v1/cluster_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { Resource } from "@/pages/Resource";
import { Resources } from "@/pages/Resources";
import { SystemClusters } from "@/pages/system/Clusters";
import { SystemClusterDetail } from "@/pages/system/ClusterDetail";
import { SystemOverview } from "@/pages/system/Overview";
import { SystemAddCluster } from "@/pages/system/AddCluster";
import { type FakeApi, renderConsole } from "../fixture";
import { dashboardApi } from "../dashboard/dashboard-fixture";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { capacityApi, capacityNode } from "./capacity-fixture";

const clusterId = "00000000-0000-4000-8000-000000000001";
const clusters = ["us-ca-1", "de-he-1", "de-he-1-b"].map((name, i) =>
	create(ClusterSchema, {
		id: i === 0 ? clusterId : `cluster-${i}`,
		name,
		region: name.slice(0, 7),
		isActive: true,
		role: ClusterRole.ALL,
		healthStatus: "healthy",
		lastHeartbeat: timestampFromMs(Date.now()),
		capacity:
			i === 2
				? undefined
				: {
						cpuMillicoresAllocatable: 8000n,
						cpuMillicoresRequested: 3500n,
						memoryBytesAllocatable: 16n * 1024n ** 3n,
						memoryBytesRequested: 1024n ** 3n,
						stale: i === 1,
					},
	}),
);
function clusterApi(scope = Scope.ADMIN) {
	return dashboardApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-reader", name: "Reader" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope }] }) })
		.on(ConfigService, {
			getConfig: () => ({
				apiVersion: "1.2.3",
				systemRetentionDays: 7,
				serviceDefaults: {
					cpu: "100m",
					memory: "128Mi",
					minReplicas: 1,
					maxReplicas: 1,
					observability: { injectOtel: true, traceSampling: 100 },
				},
			}),
		})
		.on(ResourceService, {
			getResource: () => ({
				resource: { id: "res-0", workspaceId: "wks-1", name: "capacity-api", slug: "capacity-api" },
			}),
			listWorkspaceResources: () => ({ resources: [] }),
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments: [] }) })
		.on(StorageAdminService, { listClusterStorage: () => ({}), listStorageProblems: () => ({}) })
		.on(ClusterAdminService, {
			listClusters: () => ({ clusters }),
			getClusterOperations: () => ({}),
			listClusterNodes: () => ({
				nodes: [capacityNode("node-0000"), capacityNode("node-0001")],
				totalCount: 2,
				sample: { id: "sample" },
			}),
			getNodeAllocations: (request) => ({
				node: capacityNode(request.node),
				sample: { id: request.sampleId },
				consumers: [],
				totalCount: 0,
			}),
		})
		.on(ObservabilityAdminService, {
			queryMetrics: () => ({
				series: [
					{
						points: [
							{ timestamp: timestampFromMs(Date.now() - 120000), value: 1.25 },
							{ timestamp: timestampFromMs(Date.now() - 60000), value: 1.5 },
						],
					},
				],
			}),
		});
}
const allocationsClient = (api: FakeApi) => createClient(ClusterAdminService, api.transport());
async function setup(api = clusterApi(), route = "/system/clusters") {
	await page.viewport(1280, 900);
	return await renderConsole(
		<Routes>
			<Route path="system" element={<SystemOverview />} />
			<Route path="system/clusters" element={<SystemClusters />} />
			<Route path="system/clusters/new" element={<SystemAddCluster />} />
			<Route path="system/clusters/:clusterId" element={<SystemClusterDetail />} />
			<Route path="dashboard" element={<h1>Dashboard</h1>} />
			<Route path="org/:orgId/wks/:workspaceId/resources" element={<Resources />} />
			<Route path="org/:orgId/wks/:workspaceId/resource/:resourceId" element={<Resource />} />
		</Routes>,
		{ api, route },
	);
}
const detail = `/system/clusters/${clusterId}`;

test("pending cluster inventory shows loading rows then reachable actions on a phone", async () => {
	const api = clusterApi();
	const held = api.hold<{ clusters: typeof clusters }>();
	api.on(ClusterAdminService, { listClusters: async () => await held.response });
	await setup(api);
	await page.viewport(390, 844);
	const table = page.getByRole("table", { name: "Clusters", exact: true });
	await expect.element(table.getByRole("columnheader", { name: "Actions", exact: true })).toBeVisible();
	await expect.poll(() => table.element().querySelectorAll('[data-slot="skeleton"]').length).toBeGreaterThan(0);
	held.release({ clusters });
	await expect.element(page.getByRole("row", { name: "Open us-ca-1", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Actions for us-ca-1", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Pause", exact: true })).toBeVisible();
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
});

for (const delayed of ["scopes", "orgs"])
	for (const path of ["/system", "/system/clusters", "/System/Clusters", "/system/clusters/new"]) {
		test(`nonoperators never expose system chrome or fleet requests with pending ${delayed} at ${path}`, async () => {
			const api = clusterApi();
			const held = api.hold<{}>();
			api.on(TokenService, { getScopes: async () => (delayed === "scopes" ? await held.response : { scopes: [] }) });
			api.on(OrgService, { listUserOrgs: async () => (delayed === "orgs" ? await held.response : { orgs: [] }) });
			let exposed = false;
			const observer = new MutationObserver(() => {
				exposed ||= document.querySelector('[data-slot="system-tag"],a[href="/system/clusters"]') !== null;
			});
			observer.observe(document, { childList: true, subtree: true });
			try {
				await setup(api, path);
				expect(api.requests(ClusterAdminService, "listClusters")).toHaveLength(0);
				held.release({});
				await expect.element(page.getByRole("heading", { name: "Page not found", exact: true })).toBeVisible();
				expect(exposed).toBe(false);
				expect(api.requests(ClusterAdminService, "listClusters")).toHaveLength(0);
			} finally {
				observer.disconnect();
			}
		});
	}

test("canceling pause sends nothing and leaves the cluster healthy", async () => {
	const { api } = await setup();
	await page.getByRole("button", { name: "Actions for us-ca-1", exact: true }).click();
	await page.getByRole("menuitem", { name: "Pause", exact: true }).click();
	const confirm = page.getByRole("alertdialog");
	await expect.element(confirm).toMatchTextContent("takes no new placements");
	await confirm.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(confirm).not.toBeInTheDocument();
	expect(api.requests(ClusterAdminService, "pauseCluster")).toHaveLength(0);
});

test("join tokens and install commands mask together and copy the actual command", async () => {
	const api = clusterApi().on(ClusterAdminService, {
		issueJoinToken: () => ({ joinToken: { token: "synthetic-join-secret" } }),
	});
	await setup(api);
	await page.getByRole("button", { name: "Actions for us-ca-1", exact: true }).click();
	await page.getByRole("menuitem", { name: "Issue join token", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Issue token", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Join token for us-ca-1", exact: true });
	await expect.element(dialog.getByRole("img", { name: "Hidden join token" })).toBeVisible();
	await expect.element(dialog.getByRole("img", { name: "Install command with the join token hidden" })).toBeVisible();
	await dialog.getByRole("button", { name: "Show join token", exact: true }).click();
	await expect.element(dialog.getByText("synthetic-join-secret", { exact: true })).toBeVisible();
	await expect.element(dialog.getByRole("img", { name: "Hidden join token" })).not.toBeInTheDocument();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await dialog.getByRole("button", { name: "Copy install command", exact: true }).click();
	expect(copy.mock.lastCall![0]).toContain("--from-literal=join-token=synthetic-join-secret");
	expect(copy.mock.lastCall![0]).toContain("oci://ghcr.io/team-loco/loco/charts/loco-worker --version 1.2.3 ");
	copy.mockRestore();
	await dialog.getByRole("button", { name: "Done", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
});

test("full cluster IDs remain copyable with large text and missing clusters are not found", async () => {
	const { router } = await setup(clusterApi(), detail);
	await page.viewport(390, 844);
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const root = document.documentElement;
	const before = root.style.fontSize;
	root.style.fontSize = "20px";
	try {
		await page.getByRole("button", { name: clusterId, exact: true }).click();
		expect(copy).toHaveBeenLastCalledWith(clusterId);
	} finally {
		root.style.fontSize = before;
		copy.mockRestore();
	}
	await router.navigate("/system/clusters/missing");
	await expect.element(page.getByRole("heading", { name: "Page not found", exact: true })).toBeVisible();
});

test("readers can inspect clusters and stale or unreported capacity but cannot mutate or add", async () => {
	const { router } = await setup(clusterApi(Scope.READ));
	await expect.element(page.getByRole("row", { name: "Open us-ca-1", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Actions for/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("link", { name: "Add cluster", exact: true })).not.toBeInTheDocument();
	await page.getByRole("row", { name: "Open de-he-1", exact: true }).click();
	await expect.element(page.getByRole("region", { name: "Capacity", exact: true })).toMatchTextContent("Stale");
	for (const name of ["Pause", "Resume", "Remove", "Restore", "Issue join token"])
		await expect.element(page.getByRole("button", { name, exact: true })).not.toBeInTheDocument();
	await router.navigate("/system/clusters/cluster-2");
	await expect
		.element(page.getByRole("region", { name: "Capacity", exact: true }).getByText("Not reported", { exact: true }))
		.toBeVisible();
	await router.navigate("/system/clusters/new");
	await expect.element(page.getByRole("heading", { name: "Page not found", exact: true })).toBeVisible();
});

test("operations retry preserves failure diagnostics and opens build logs at the failure time", async () => {
	let failed = true;
	const failureAt = Date.now() - 6 * 3600000;
	const api = clusterApi()
		.on(ClusterAdminService, {
			getClusterOperations: () => {
				if (failed) throw new ConnectError("Activity temporarily unavailable", Code.Unavailable);
				return {
					workloads: [
						{
							id: "build-1",
							kind: "build",
							resourceName: "synthetic-build",
							status: "failed",
							message: "The build failed while installing dependencies.",
							detail: "OOMKilled",
							facts: { exitCode: 137, restarts: 3, maxRestarts: 2 },
							unservedDomains: ["web.apps.example.test"],
							orgId: "org-1",
							workspaceId: "ws-1",
							updatedAt: timestampFromMs(failureAt),
						},
					],
				};
			},
		})
		.on(ObservabilityAdminService, { queryMetrics: () => ({}) });
	await setup(api, detail);
	await page.getByRole("row", { name: "Inspect node-0001", exact: true }).click();
	const issues = page.getByRole("region", { name: "Issues", exact: true });
	await expect.element(issues.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
	failed = false;
	await issues.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(issues).toMatchTextContent("The build failed while installing dependencies.");
	await expect.element(issues).toMatchTextContent(/Exit code\s*137/);
	await expect.element(issues).toMatchTextContent(/Restarts\s*3/);
	await expect.element(issues).toMatchTextContent(/Restart limit\s*2/);
	await expect
		.element(issues)
		.toMatchTextContent("The cluster running this region does not serve web.apps.example.test.");
	const href = new URL(
		issues.getByRole("link", { name: "synthetic-build", exact: true }).element().getAttribute("href")!,
		location.origin,
	);
	expect(href.pathname).toBe("/org/org-1/wks/ws-1/observability");
	expect(href.searchParams.get("view")).toBe("logs");
	expect(href.searchParams.get("q")).toBe("build:build-1");
	expect(href.searchParams.get("at")).toBe(String(failureAt));
	await expect.element(page.getByText("No data in this range", { exact: true })).toHaveLength(2);
});

test("the cluster page links a system admin to the cluster's audit log", async () => {
	await setup(clusterApi(), detail);
	await expect.element(page.getByRole("region", { name: "Issues", exact: true })).toBeVisible();
	const audit = page
		.getByRole("region", { name: "Details", exact: true })
		.getByRole("link", { name: "Audit log", exact: true });
	const href = new URL(audit.element().getAttribute("href")!, location.origin);
	expect(href.pathname).toBe("/system/audit");
	expect(href.searchParams.get("target")).toBe(clusterId);
});

test("a system reader's cluster page has no link to the audit log it cannot read", async () => {
	await setup(clusterApi(Scope.READ), detail);
	await expect.element(page.getByRole("region", { name: "Details", exact: true })).toBeVisible();
	await expect
		.element(page.getByRole("region", { name: "Details", exact: true }).getByRole("link", { name: "Audit log" }))
		.not.toBeInTheDocument();
});

test("node source failures preserve agent capacity and management with a retry", async () => {
	const api = clusterApi().on(ClusterAdminService, {
		listClusterNodes: () => {
			throw new ConnectError("Capacity source unavailable", Code.Unavailable);
		},
	});
	await setup(api, detail);
	await expect
		.element(page.getByRole("region", { name: "Capacity", exact: true }))
		.toMatchTextContent("4.5 vCPU unreserved");
	await expect
		.element(
			page.getByRole("region", { name: "Nodes", exact: true }).getByRole("button", { name: "Retry", exact: true }),
		)
		.toBeVisible();
	await expect.element(page.getByRole("button", { name: "Issue join token", exact: true })).toBeVisible();
});

test("the nodes banner stays up with a busy Retry while a retry is in flight", async () => {
	const api = clusterApi();
	const retried = api.hold<{ nodes: ReturnType<typeof capacityNode>[]; totalCount: number }>();
	let reads = 0;
	api.on(ClusterAdminService, {
		listClusterNodes: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("Capacity source unavailable", Code.Unavailable);
			return await retried.response;
		},
	});
	await setup(api, detail);
	const nodes = page.getByRole("region", { name: "Nodes", exact: true });
	await nodes.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(nodes.getByText("Couldn’t load nodes", { exact: true })).toBeVisible();
	await expect.element(nodes.getByRole("button", { name: /Retrying$/ })).toHaveAttribute("aria-busy", "true");
	retried.release({ nodes: [capacityNode("node-0000")], totalCount: 1 });
	await expect.element(nodes.getByText("Couldn’t load nodes", { exact: true })).not.toBeInTheDocument();
});

test("the fleet error panel stays up with a busy Retry while a retry is in flight", async () => {
	const api = clusterApi();
	const retried = api.hold<{ clusters: typeof clusters }>();
	let reads = 0;
	api.on(ClusterAdminService, {
		listClusters: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("fleet unavailable", Code.Unavailable);
			return await retried.response;
		},
	});
	await setup(api, "/system");
	const alert = page.getByRole("alert");
	await expect.element(alert).toBeVisible();
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(alert.getByRole("button", { name: /Retrying$/ })).toHaveAttribute("aria-busy", "true");
	retried.release({ clusters });
	await expect.element(alert).not.toBeInTheDocument();
});

test("node and cluster transitions clear previous usage while sending installation-scoped metrics", async () => {
	const api = capacityApi(clusterApi());
	const held = api.hold<{}>();
	let pending = false;
	api.on(ObservabilityAdminService, {
		queryMetrics: async () => {
			if (pending) return await held.response;
			return { series: [{ points: [{ timestamp: timestampFromMs(Date.now() - 60000), value: 1 }] }] };
		},
	});
	const { router } = await setup(api, detail);
	await page.getByRole("row", { name: "Inspect node-0000", exact: true }).click();
	const signals = () => [...document.querySelectorAll('[data-slot="node-runtime-signal"]')];
	await expect
		.poll(() => document.querySelectorAll('[aria-label="CPU over time"],[aria-label="Memory over time"]').length)
		.toBe(2);
	pending = true;
	await page.getByRole("row", { name: "Inspect node-0001", exact: true }).click();
	await expect
		.poll(() => signals().flatMap((signal) => [...signal.querySelectorAll('[data-slot="skeleton"]')]).length)
		.toBe(2);
	await expect
		.poll(() => document.querySelectorAll('[aria-label="CPU over time"],[aria-label="Memory over time"]').length)
		.toBe(0);
	await router.navigate("/system/clusters/cluster-1");
	await expect
		.poll(
			() =>
				api
					.requests(ObservabilityAdminService, "queryMetrics")
					.filter((r) => r.params!.attributes["cluster"] === "cluster-1").length,
		)
		.toBe(6);
	await expect
		.poll(() => signals().flatMap((signal) => [...signal.querySelectorAll('[data-slot="skeleton"]')]).length)
		.toBe(2);
	for (const request of api.requests(ObservabilityAdminService, "queryMetrics")) {
		expect(request.params).toMatchObject({
			aggregation: "avg",
		});
		expect([
			"k8s.node.cpu.usage",
			"k8s.node.memory.working_set",
			"loco_pod_cpu_request_cores",
			"k8s.node.allocatable_cpu",
			"loco_pod_memory_request_bytes",
			"k8s.node.allocatable_memory",
		]).toContain(request.params!.metricName);
		expect(request.params!.attributes["cluster"]).toBeTruthy();
	}
	expect(
		api.requests(ObservabilityAdminService, "queryMetrics").some((r) => r.params!.attributes["node"] === "node-0001"),
	).toBe(true);
	await expect.element(page.getByRole("row", { name: "Inspect node-0000", exact: true })).not.toMatchTextContent("%");
	await expect
		.poll(
			() =>
				api.requests(ClusterAdminService, "getNodeAllocations").filter((request) => request.clusterId === "cluster-1")
					.length,
		)
		.toBeGreaterThan(0);
	for (const request of api.requests(ClusterAdminService, "getNodeAllocations"))
		expect(request.sampleId).toBe(`sample:${request.clusterId}`);
	held.release({});
	await expect.element(page.getByText("No data in this range", { exact: true })).toHaveLength(2);
});

test("large node and consumer inventories stay bounded and stale reservations retain every group", async () => {
	const { api } = await setup(capacityApi(clusterApi()), "/system/clusters/cluster-1");
	const nodes = page.getByRole("region", { name: "Nodes", exact: true });
	await expect.element(page.getByRole("row", { name: "Inspect node-0009", exact: true })).toBeVisible();
	await nodes.getByRole("button", { name: "Next page", exact: true }).first().click();
	await expect.element(page.getByRole("row", { name: "Inspect node-0010", exact: true })).toBeVisible();
	await page.getByRole("textbox", { name: "Find a node", exact: true }).fill("node-0999");
	await page.getByRole("row", { name: "Inspect node-0999", exact: true }).click();
	await expect.poll(() => document.querySelector('[data-slot="allocation-treemap"]')?.children.length).toBe(13);
	await page.getByRole("button", { name: /^Inspect Other:/ }).click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.remainderOnly).toBe(true);
	await page.getByRole("textbox", { name: "Search reservations", exact: true }).fill("0999");
	const consumers = page.getByRole("table", { name: "Reservations", exact: true });
	await expect.element(consumers.getByRole("button", { name: "env-0999", exact: true })).toBeVisible();
	await expect.element(consumers.getByRole("row")).toHaveLength(2);
});

test("failed reservation searches keep correction controls and recover to resource navigation", async () => {
	const api = capacityApi(clusterApi());
	const client = allocationsClient(api);
	api.on(ClusterAdminService, {
		getNodeAllocations: async (request) => {
			if (request.query === "rejected-search") throw new ConnectError("invalid allocation query", Code.InvalidArgument);
			return await client.getNodeAllocations(request);
		},
	});
	const { router } = await setup(api, detail);
	const search = page.getByRole("textbox", { name: "Search reservations", exact: true });
	await expect.element(search).toHaveAttribute("maxlength", "200");
	await search.fill("rejected-search");
	await expect.element(page.getByText("Couldn’t load node reservations", { exact: true })).toBeVisible();
	await expect.element(search).toBeEnabled();
	await expect.element(page.getByRole("button", { name: "All namespaces", exact: true })).toBeVisible();
	await search.fill("0999");
	await expect.element(page.getByRole("table", { name: "Reservations", exact: true }).getByRole("row")).toHaveLength(2);
	await page.getByRole("button", { name: /^Inspect env-0000:/ }).click();
	const link = page.getByRole("link", { name: "Resource 0", exact: true });
	await expect.element(link).toHaveAttribute("href", "/org/org-1/wks/wks-1/resource/res-0");
	await link.click();
	expect(router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-0");
	await expect.element(page.getByRole("heading", { name: "capacity-api", exact: true })).toBeVisible();
});

test("native usage loads before reservations have ever reported", async () => {
	const api = clusterApi().on(ClusterAdminService, {
		listClusterNodes: () => ({ nodes: [{ name: "node-without-sample", ready: true }], totalCount: 1 }),
	});
	await setup(api, detail);
	await page.getByRole("row", { name: "Inspect node-without-sample", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "CPU", exact: true })).toBeVisible();
	await expect
		.poll(() => document.querySelectorAll('[aria-label="CPU over time"],[aria-label="Memory over time"]').length)
		.toBe(2);
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBeGreaterThanOrEqual(2);
	expect(api.requests(ClusterAdminService, "getNodeAllocations")).toHaveLength(0);
	for (const request of api.requests(ObservabilityAdminService, "queryMetrics"))
		expect(request.params!.attributes).toEqual({ cluster: clusterId, node: "node-without-sample" });
});

test("the pinned inspector refreshes a node even after it is paged off the list", async () => {
	vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
	try {
		const api = capacityApi(clusterApi());
		const client = allocationsClient(api);
		let shrunk = false;
		api.on(ClusterAdminService, {
			getNodeAllocations: async (request) => {
				const response = await client.getNodeAllocations(request);
				if (shrunk) {
					response.node = create(NodeCapacitySchema, {
						name: request.node,
						ready: true,
						cpuMillicoresAllocatable: 4000n,
						cpuMillicoresRequested: 100n,
					});
					response.sample!.stale = true;
				}
				return response;
			},
		});
		await setup(api, detail);
		await page.getByRole("row", { name: "Inspect node-0000", exact: true }).click();
		const inspector = () => document.querySelector('[data-node="node-0000"]');
		await expect.poll(() => inspector()?.textContent).toContain("CPU 7 vCPU / 8 vCPU");
		await page
			.getByRole("region", { name: "Nodes", exact: true })
			.getByRole("button", { name: "Next page", exact: true })
			.first()
			.click();
		await expect.element(page.getByRole("row", { name: "Inspect node-0000", exact: true })).not.toBeInTheDocument();
		shrunk = true;
		await vi.advanceTimersByTimeAsync(31000);
		await expect.poll(() => inspector()?.textContent).toContain("CPU 0.1 vCPU / 4 vCPU");
		await expect.poll(() => inspector()?.textContent).toContain("Reservations stale");
	} finally {
		vi.useRealTimers();
	}
});

test("system switching changes navigation and returns to each originating organization path", async () => {
	const { router } = await setup(clusterApi(), "/dashboard");
	for (const origin of [
		"/dashboard",
		"/org/acme/wks/shared/resources",
		"/org/ops/wks/main/resources",
		"/org/labs/wks/bench/resources",
	]) {
		await router.navigate(origin);
		await page.getByRole("button", { name: /Reader$/ }).click();
		const toggle = page.getByRole("menuitemcheckbox", { name: "System", exact: true });
		await expect.element(toggle).toHaveAttribute("aria-checked", "false");
		await toggle.click();
		await expect.element(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
		await expect
			.element(page.elementLocator(document.querySelector('[data-slot="system-tag"]')!))
			.toHaveTextContent("System");
		await expect.element(page.getByRole("link", { name: "Clusters", exact: true })).toBeVisible();
		await expect.element(page.getByRole("link", { name: "Resources", exact: true })).not.toBeInTheDocument();
		await page.getByRole("button", { name: /Reader$/ }).click();
		await expect.element(toggle).toHaveAttribute("aria-checked", "true");
		await toggle.click();
		await expect.poll(() => router.state.location.pathname).toBe(origin);
		await expect.poll(() => document.querySelector('[data-slot="system-tag"]')).toBeNull();
	}
});

test("cluster telemetry timestamps distinguish stale receipt from never received", async () => {
	const api = clusterApi().on(ClusterAdminService, {
		listTelemetryFreshness: () => ({
			clusters: [
				{ clusterId, lastReceivedAt: timestampFromMs(Date.parse("2026-01-02T03:04:05Z")), stale: true },
				{ clusterId: "cluster-1" },
			],
		}),
	});
	await setup(api);
	const reported = page.getByRole("row", { name: "Open us-ca-1", exact: true });
	await expect.poll(() => reported.element().querySelector('time[datetime="2026-01-02T03:04:05.000Z"]')).not.toBeNull();
	await expect.element(reported).toMatchTextContent("Stale");
	await expect.element(page.getByRole("row", { name: "Open de-he-1", exact: true })).toMatchTextContent("Never");
});

test("a nonoperator's account menu has no system switch", async () => {
	const api = clusterApi().on(TokenService, { getScopes: () => ({ scopes: [] }) });
	await setup(api, "/dashboard");
	await page.getByRole("button", { name: /Reader$/ }).click();
	await expect.element(page.getByRole("menuitem", { name: "Organizations", exact: true })).toBeVisible();
	await expect.element(page.getByRole("menuitemcheckbox", { name: "System", exact: true })).not.toBeInTheDocument();
});

test("a system reader can switch to the System overview", async () => {
	await setup(clusterApi(Scope.READ), "/dashboard");
	await page.getByRole("button", { name: /Reader$/ }).click();
	const toggle = page.getByRole("menuitemcheckbox", { name: "System", exact: true });
	await expect.element(toggle).toBeVisible();
	await toggle.click();
	await expect.element(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
});
