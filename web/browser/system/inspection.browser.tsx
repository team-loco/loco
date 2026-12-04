import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService, ClusterFreshnessSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { Observability } from "@/pages/Observability";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { ClusterNodes } from "@/pages/system/ClusterNodes";
import { SystemClusterEvents } from "@/pages/system/ClusterEvents";
import { LastTelemetry } from "@/pages/system/ClusterTable";
import { SystemTime } from "@/pages/system/shared";
import { renderConsole } from "../fixture";
import { eventsApi } from "../activity/activity-fixture";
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

export function inspectionApi() {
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
		.on(ObservabilityService, {
			queryMetrics: (request) => ({
				series: [
					{
						points: Array.from({ length: 13 }, (_, i) => ({
							timestamp: timestampFromMs(at - (12 - i) * 300_000),
							value: request.metricName.includes("memory") ? 1024 ** 3 : 0.25 + i * 0.03,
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
	const requests = api.requests(ObservabilityService, "queryMetrics");
	for (const metricName of ["k8s.node.cpu.usage", "loco_pod_cpu_request_cores", "k8s.node.allocatable_cpu"])
		expect(requests.find((request) => request.metricName === metricName)?.sumPods).toBe(true);
	await page.getByRole("button", { name: /Past hour/ }).click();
	await page.getByRole("button", { name: /Past 4 hours/ }).click();
	await expect
		.poll(() => {
			const request = api.requests(ObservabilityService, "queryMetrics").at(-1);
			return Number(request?.endTime?.seconds ?? 0n) - Number(request?.startTime?.seconds ?? 0n);
		})
		.toBe(4 * 3600);
	await page.getByRole("table", { name: "Nodes", exact: true }).getByRole("row").filter({ hasText: "node-a" }).click();
	await page.getByRole("textbox", { name: "Find a node", exact: true }).fill("missing");
	await expect.poll(() => api.requests(ClusterAdminService, "listClusterNodes").at(-1)?.query).toBe("missing");
	await expect.element(page.getByRole("button", { name: /Past 4 hours/ })).toBeVisible();
});

test("system dates respect the viewer's local 12-hour preference", async () => {
	localStorage.setItem("loco-tz", "local");
	localStorage.setItem("loco-clock", "12");
	const date = new Date(2026, 11, 3, 23, 51);
	await renderConsole(
		<>
			<SystemTime ts={timestampFromMs(date.getTime())} />
			<LastTelemetry
				freshness={create(ClusterFreshnessSchema, { lastReceivedAt: timestampFromMs(date.getTime()) })}
				error={null}
			/>
		</>,
		{ api: systemApi(), route: "/system" },
	);
	await expect.element(page.getByRole("main")).toMatchTextContent("11:51:00 PM");
	const times = page.getByRole("main").element().querySelectorAll("time");
	expect(times[1]?.title).toContain("11:51:00 PM");
});

test("cluster event history shares searchable filters and the event detail drawer", async () => {
	const api = inspectionApi().on(EventService, {
		listEvents: (request) => ({
			events: request.filter?.query.includes("absent")
				? []
				: [
						{
							id: "event-1",
							type: "cluster.degraded",
							title: "Degraded in us-ca-1",
							severity: "error",
							region: "us-ca-1",
							message: "Upstream registry returned HTTP 503",
							reason: "upstream_unavailable",
							subjectType: "cluster",
							subjectId: clusterId,
							occurredAt: timestampFromMs(at),
							producer: { type: "agent", id: clusterId },
						},
					],
			totalCount: 1,
			facets: [],
		}),
		async *streamEvents() {},
	});
	await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events?live=0`,
		path: "/system/clusters/:clusterId/events",
	});
	const table = page.getByRole("table", { name: "Events", exact: true });
	await expect.element(table).toMatchTextContent("Upstream registry returned HTTP 503");
	expect(api.requests(EventService, "listEvents").at(-1)?.clusterId).toBe(clusterId);
	await table.getByRole("row").filter({ hasText: "Degraded in us-ca-1" }).click();
	await expect.element(page.getByRole("dialog")).toMatchTextContent("upstream_unavailable");
	await page.getByRole("button", { name: "Event actions", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: "Open resource", exact: true })).not.toBeInTheDocument();
	const logs = new URL(
		page.getByRole("menuitem", { name: "View logs", exact: true }).element().getAttribute("href")!,
		location.origin,
	);
	expect(logs.pathname).toBe("/system/logs");
	expect(logs.searchParams.get("q")).toBe(`@cluster:${clusterId}`);
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "Close event", exact: true }).click();
	await page.getByRole("textbox", { name: "Search events", exact: true }).fill("absent");
	await expect.poll(() => api.requests(EventService, "listEvents").at(-1)?.filter?.query).toBe("absent");
});

test("cluster event resource actions keep the event's tenant and environment", async () => {
	const api = inspectionApi()
		.on(ResourceService, {
			listWorkspaceResources: () => ({
				resources: [{ id: "resource-event", workspaceId: "wks-1", name: "Frontend service", slug: "frontend" }],
			}),
			getResource: () => ({
				resource: { id: "resource-event", workspaceId: "wks-1", name: "Frontend service", slug: "frontend" },
			}),
		})
		.on(EventService, {
			listEvents: () => ({
				events: [
					{
						id: "resource-event",
						type: "resource.degraded",
						title: "Resource degraded",
						severity: "error",
						orgId: "org-1",
						workspaceId: "wks-1",
						resourceId: "resource-event",
						environmentId: "env-1",
						occurredAt: timestampFromMs(at),
						data: { resource_name: "frontend" },
						producer: { type: "agent", id: clusterId },
					},
				],
				totalCount: 1,
			}),
			async *streamEvents() {},
		});
	const mounted = await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events?live=0`,
		path: "/system/clusters/:clusterId/events",
	});
	await page
		.getByRole("table", { name: "Events", exact: true })
		.getByRole("row")
		.filter({ hasText: "Resource degraded" })
		.click();
	await page.getByRole("button", { name: "Event actions", exact: true }).click();
	await expect
		.element(page.getByRole("menuitem", { name: "Open resource", exact: true }))
		.toHaveAttribute("href", "/org/org-1/wks/wks-1/resource/resource-event?env=env-1");
	const diagnostic = new URL(
		page.getByRole("menuitem", { name: "View logs", exact: true }).element().getAttribute("href")!,
		location.origin,
	);
	expect(diagnostic.pathname).toBe("/org/org-1/wks/wks-1/observability");
	expect(diagnostic.searchParams.get("env")).toBe("env-1");
	expect(diagnostic.searchParams.get("r")).toBe("frontend");
	expect(api.requests(ResourceService, "getResource").at(-1)?.key).toMatchObject({
		case: "resourceId",
		value: "resource-event",
	});
	await mounted.unmount();
	const destinationApi = eventsApi().on(ResourceService, {
		listWorkspaceResources: () => ({
			resources: [{ id: "resource-event", workspaceId: "wks-1", name: "Frontend service", slug: "frontend" }],
		}),
	});
	await renderConsole(<Observability />, {
		api: destinationApi,
		route: diagnostic.pathname + diagnostic.search,
		path: "/org/:orgId/wks/:workspaceId/*",
	});
	await expect
		.poll(() =>
			destinationApi
				.requests(ObservabilityService, "queryLogs")
				.some((request) => request.workspaceId === "wks-1" && request.query.includes("@resource:frontend")),
		)
		.toBe(true);
});

test("cached workspace environments do not narrow cluster event history or streams", async () => {
	const api = inspectionApi().on(EventService, {
		listEvents: () => ({
			events: [
				{ id: "cached-scope", title: "Cluster recovered", type: "cluster.recovered", occurredAt: timestampFromMs(at) },
			],
			totalCount: 1,
		}),
		async *streamEvents() {},
	});
	const { queryClient } = await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events`,
		path: "/system/clusters/:clusterId/events",
	});
	const cached = queryClient
		.getQueryCache()
		.getAll()
		.find((query) => (query.queryKey[1] as { methodName?: string }).methodName === "ListEnvironments");
	expect(cached).toBeDefined();
	queryClient.setQueryData(cached!.queryKey, { environments: [{ id: "cached-workspace-env", slug: "old" }] });
	await page.getByRole("textbox", { name: "Search events", exact: true }).fill("cache-check");
	await expect.poll(() => api.requests(EventService, "listEvents").at(-1)?.filter?.query).toBe("cache-check");
	for (const request of api.requests(EventService, "listEvents")) expect(request.environmentId).toBe("");
	for (const request of api.requests(EventService, "streamEvents")) expect(request.environmentId).toBe("");
});

test("live cluster arrivals refresh rows and counts with omitted default query fields", async () => {
	const api = inspectionApi();
	const entries = [
		{ id: "initial", title: "Cluster recovered", type: "cluster.recovered", occurredAt: timestampFromMs(at) },
	];
	const arrival = api.hold<{ events: typeof entries; cursor: string }>();
	const keepOpen = api.hold<{ events: typeof entries; cursor: string }>();
	api.on(EventService, {
		listEvents: () => ({ events: [...entries], totalCount: entries.length, streamCursor: "initial-cursor" }),
		async *streamEvents() {
			yield await arrival.response;
			yield await keepOpen.response;
		},
	});
	await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events`,
		path: "/system/clusters/:clusterId/events",
	});
	const all = page.getByRole("region", { name: "Events", exact: true }).getByRole("button", { name: /^All/ });
	await expect.element(all).toMatchTextContent("1");
	await expect.poll(() => api.requests(EventService, "streamEvents").length).toBeGreaterThan(0);
	const next = { id: "arrived", title: "Cluster degraded", type: "cluster.degraded", occurredAt: timestampFromMs(at) };
	entries.push(next);
	arrival.release({ events: [next], cursor: "arrival-cursor" });
	await expect.element(all).toMatchTextContent("2");
	await expect.element(page.getByRole("table", { name: "Events", exact: true })).toMatchTextContent("Cluster degraded");
});
