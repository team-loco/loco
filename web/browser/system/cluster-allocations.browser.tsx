import { create } from "@bufbuild/protobuf";
import {
	ClusterAdminService,
	GetNodeAllocationsResponseSchema,
	type GetNodeAllocationsResponse,
} from "@gen/loco/cluster/v1/cluster_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { beforeAll, expect, test } from "vitest";
import { page } from "vitest/browser";
import { ClusterNodes } from "@/pages/system/ClusterNodes";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
import { renderConsole } from "../fixture";
import { systemApi } from "./system-fixture";

const clusterId = "00000000-0000-4000-8000-000000000001";
const at = Date.now();
const consumers = [
	{ id: "loco-system", name: "loco-system", kind: "namespace", cpuMillicores: 700n, memoryBytes: 1024n ** 3n, pods: 3 },
	{ id: "loco-obs", name: "loco-obs", kind: "namespace", cpuMillicores: 300n, memoryBytes: 2n * 1024n ** 3n, pods: 2 },
];
const node = (name: string) => ({
	name,
	ready: true,
	cpuMillicoresAllocatable: 4000n,
	memoryBytesAllocatable: 8n * 1024n ** 3n,
	cpuMillicoresRequested: 1000n,
	memoryBytesRequested: 3n * 1024n ** 3n,
	capacityReportedAt: timestampFromMs(at),
});

const allocations = (name: string, rows: typeof consumers) =>
	create(GetNodeAllocationsResponseSchema, {
		node: node(name),
		sample: { id: "sample:1", reportedAt: timestampFromMs(at) },
		top: rows,
		consumers: rows,
		totalCount: rows.length,
	});

function inspectionApi() {
	return systemApi()
		.on(ClusterAdminService, {
			listClusters: () => ({ clusters: [{ id: clusterId, name: "staging-us-ca-1", region: "us-ca-1" }] }),
			listClusterNodes: (request) => ({
				nodes: request.query === "missing" ? [] : [node("node-a"), node("node-b")],
				totalCount: 2,
				sample: { id: "sample:1", reportedAt: timestampFromMs(at) },
			}),
			getNodeAllocations: (request) => {
				let rows =
					request.namespace === ""
						? consumers
						: [
								{
									id: "loco-controller-a",
									name: "loco-controller-a",
									kind: "pod",
									cpuMillicores: 500n,
									memoryBytes: 512n * 1024n ** 2n,
									pods: 1,
								},
								{
									id: "loco-controller-b",
									name: "loco-controller-b",
									kind: "pod",
									cpuMillicores: 200n,
									memoryBytes: 512n * 1024n ** 2n,
									pods: 1,
								},
							];
				rows = rows.filter((row) => row.name.includes(request.query));
				if (request.sort === "name")
					rows = rows.toSorted((a, b) => a.name.localeCompare(b.name) * (request.ascending ? 1 : -1));
				return {
					node: node(request.node),
					sample: { id: request.sampleId, reportedAt: timestampFromMs(at) },
					top: rows,
					consumers: rows,
					totalCount: rows.length,
					namespace: request.namespace,
					memory: request.memory,
				};
			},
		})
		.on(ObservabilityAdminService, {
			queryMetrics: (request) => ({
				series: [
					{
						points: Array.from({ length: 13 }, (_, i) => ({
							timestamp: timestampFromMs(at - (12 - i) * 300_000),
							value: request.params!.metricName.includes("memory") ? 1024 ** 3 : 0.25 + i * 0.03,
						})),
					},
				],
			}),
		});
}

test("cluster inspection starts across nodes, drills into system pods and sorts on the server", async () => {
	const api = inspectionApi();
	await page.viewport(1440, 1000);
	await renderConsole(<ClusterNodes clusterId={clusterId} />, { api, route: `/system/clusters/${clusterId}` });
	const table = page.getByRole("table", { name: "Reservations", exact: true });
	await expect.element(table.getByRole("button", { name: "loco-system", exact: true })).toBeVisible();
	expect(api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.node).toBe("");
	await table.getByRole("button", { name: "loco-system", exact: true }).click();
	await expect.element(table).toMatchTextContent("loco-controller-a");
	expect(api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.namespace).toBe("loco-system");
	await page.getByRole("button", { name: "Memory", exact: true }).click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.sort).toBe("memory");
	await table.getByRole("columnheader", { name: "Pod", exact: true }).getByRole("button").click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.sort).toBe("name");
	await page.getByRole("textbox", { name: "Search reservations", exact: true }).fill("controller-b");
	await expect.element(table).not.toMatchTextContent("loco-controller-a");
	await expect.element(table).toMatchTextContent("loco-controller-b");
});

test("a search keeps the node's reservations until it answers, and another node never shows them", async () => {
	const api = inspectionApi();
	const searched = api.hold<GetNodeAllocationsResponse>();
	const other = api.hold<GetNodeAllocationsResponse>();
	api.on(ClusterAdminService, {
		listClusters: () => ({ clusters: [{ id: clusterId, name: "staging-us-ca-1", region: "us-ca-1" }] }),
		listClusterNodes: () => ({
			nodes: [node("node-a"), node("node-b")],
			totalCount: 2,
			sample: { id: "sample:1", reportedAt: timestampFromMs(at) },
		}),
		getNodeAllocations: async (request) => {
			if (request.node === "node-b") return await other.response;
			if (request.query !== "") return await searched.response;
			return allocations(request.node, consumers);
		},
	});
	await page.viewport(1440, 1000);
	await renderConsole(<ClusterNodes clusterId={clusterId} />, { api, route: `/system/clusters/${clusterId}` });
	const table = page.getByRole("table", { name: "Reservations", exact: true });
	await page.getByRole("row", { name: "Inspect node-a", exact: true }).click();
	await expect.element(table).toMatchTextContent("loco-system");
	await page.getByRole("textbox", { name: "Search reservations", exact: true }).fill("obs");
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.query).toBe("obs");
	await expect.element(table).toMatchTextContent("loco-system");
	searched.release(allocations("node-a", consumers.slice(1)));
	await expect.element(table).not.toMatchTextContent("loco-system");
	await expect.element(table).toMatchTextContent("loco-obs");

	await page.getByRole("row", { name: "Inspect node-b", exact: true }).click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.node).toBe("node-b");
	await expect.element(table).not.toBeInTheDocument();
	other.release(allocations("node-b", consumers.slice(0, 1)));
	await expect.element(table).toMatchTextContent("loco-system");
});

const sharedName = [
	{ id: "loco-ws-aaa-prod", workspaceId: "ws-a", workspaceName: "shop", environmentName: "production", orgId: "org-a" },
	{ id: "loco-ws-bbb-prod", workspaceId: "ws-b", workspaceName: "shop", environmentName: "production", orgId: "org-b" },
	{ id: "loco-ws-aaa-stage", workspaceId: "ws-a", workspaceName: "shop", environmentName: "staging", orgId: "org-a" },
	{ id: "loco-system", workspaceId: "", workspaceName: "", environmentName: "", orgId: "" },
].map((row, i) => ({
	...row,
	name: row.id,
	kind: "namespace",
	cpuMillicores: BigInt(900 - i * 100),
	memoryBytes: 1024n ** 3n,
	pods: 1,
}));

test("workspace namespaces show the workspace and environment and the namespace on hover, keyed by id", async () => {
	const api = systemApi().on(ClusterAdminService, {
		listClusters: () => ({ clusters: [{ id: clusterId, name: "staging-us-ca-1", region: "us-ca-1" }] }),
		listClusterNodes: () => ({
			nodes: [node("node-a")],
			totalCount: 1,
			sample: { id: "sample:1", reportedAt: timestampFromMs(at) },
		}),
		getNodeAllocations: (request) => ({
			node: node(request.node),
			sample: { id: request.sampleId, reportedAt: timestampFromMs(at) },
			top: sharedName,
			consumers: sharedName,
			totalCount: sharedName.length,
			memory: request.memory,
		}),
	});
	await page.viewport(1440, 1000);
	await renderConsole(<ClusterNodes clusterId={clusterId} />, { api, route: `/system/clusters/${clusterId}` });
	const table = page.getByRole("table", { name: "Reservations", exact: true });
	await expect.element(table.getByRole("button", { name: "loco-system", exact: true })).toBeVisible();
	expect(table.getByRole("button", { name: "shop / production", exact: true }).all()).toHaveLength(2);
	await expect.element(table.getByRole("button", { name: "shop / staging", exact: true })).toBeVisible();
	await expect.element(table).not.toMatchTextContent("loco-ws-aaa-prod");

	const tiles = page.getByRole("button", { name: /^Inspect shop \/ production:/ });
	expect(tiles.all()).toHaveLength(2);
	await tiles.nth(1).hover();
	const tip = page.getByRole("tooltip");
	await expect.element(tip.getByText("shop / production", { exact: true })).toBeVisible();
	await expect.element(tip).toMatchTextContent("loco-ws-bbb-prod");
	await tiles.nth(1).click();
	await expect.poll(() => api.requests(ClusterAdminService, "getNodeAllocations").at(-1)?.workspaceId).toBe("ws-b");
});

beforeAll(showTitlesAsTooltips);

test("a truncated workspace name shows one tooltip with the label and the namespace", async () => {
	const long = "a-workspace-name-far-too-long-to-fit-in-the-namespace-column-of-the-reservation-table-at-any-width";
	const row = {
		id: "loco-ws-long",
		name: "loco-ws-long",
		workspaceName: long,
		environmentName: "production",
		kind: "namespace",
		cpuMillicores: 500n,
		memoryBytes: 1024n ** 3n,
		pods: 1,
	};
	const api = systemApi().on(ClusterAdminService, {
		listClusters: () => ({ clusters: [{ id: clusterId, name: "staging-us-ca-1", region: "us-ca-1" }] }),
		listClusterNodes: () => ({
			nodes: [node("node-a")],
			totalCount: 1,
			sample: { id: "sample:1", reportedAt: timestampFromMs(at) },
		}),
		getNodeAllocations: (request) => ({
			node: node(request.node),
			sample: { id: request.sampleId, reportedAt: timestampFromMs(at) },
			top: [row],
			consumers: [row],
			totalCount: 1,
			memory: request.memory,
		}),
	});
	await page.viewport(1440, 1000);
	await renderConsole(<ClusterNodes clusterId={clusterId} />, { api, route: `/system/clusters/${clusterId}` });
	const cell = page
		.getByRole("table", { name: "Reservations", exact: true })
		.getByRole("button", { name: `${long} / production` });
	await cell.hover();
	const tip = () => document.querySelector('[data-slot="tooltip-content"]')?.textContent;
	await expect.poll(tip).toBe(`${long} / productionloco-ws-long`);
	await new Promise((resolve) => setTimeout(resolve, 600));
	expect(document.getElementById("loco-tip")?.classList.contains("on")).toBe(false);
});
