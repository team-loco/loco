import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EventAdminService } from "@gen/loco/admin/v1/event_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Observability } from "@/pages/Observability";
import { SystemClusterEvents } from "@/pages/system/ClusterEvents";
import { renderConsole } from "../fixture";
import { eventsApi } from "../activity/activity-fixture";
import { systemApi } from "./system-fixture";
const clusterId = "00000000-0000-4000-8000-000000000001";
const at = Date.now();
function inspectionApi() {
	return systemApi().on(ClusterAdminService, {
		listClusters: () => ({ clusters: [{ id: clusterId, name: "staging-us-ca-1", region: "us-ca-1" }] }),
	});
}
test("cluster event history shares searchable filters and the event detail drawer", async () => {
	const api = inspectionApi().on(EventAdminService, {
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
	expect(api.requests(EventAdminService, "listEvents").at(-1)?.clusterId).toBe(clusterId);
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
	await expect.poll(() => api.requests(EventAdminService, "listEvents").at(-1)?.filter?.query).toBe("absent");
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
		.on(EventAdminService, {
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
	const api = inspectionApi();
	const keepOpen = api.hold<{ events: never[]; cursor: string }>();
	api.on(EventAdminService, {
		listEvents: () => ({
			events: [
				{ id: "cached-scope", title: "Cluster recovered", type: "cluster.recovered", occurredAt: timestampFromMs(at) },
			],
			totalCount: 1,
			streamCursor: "cached-scope-cursor",
		}),
		async *streamEvents() {
			yield await keepOpen.response;
		},
	});
	const { queryClient } = await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events`,
		path: "/system/clusters/:clusterId/events",
	});
	await expect.poll(() => api.requests(EventAdminService, "streamEvents").length).toBeGreaterThan(0);
	const cached = queryClient
		.getQueryCache()
		.getAll()
		.find((query) => (query.queryKey[1] as { methodName?: string }).methodName === "ListEnvironments");
	expect(cached).toBeDefined();
	queryClient.setQueryData(cached!.queryKey, { environments: [{ id: "cached-workspace-env", slug: "old" }] });
	await page.getByRole("textbox", { name: "Search events", exact: true }).fill("cache-check");
	await expect.poll(() => api.requests(EventAdminService, "listEvents").at(-1)?.filter?.query).toBe("cache-check");
	const streamsBeforeReconnect = api.requests(EventAdminService, "streamEvents").length;
	await page.getByRole("button", { name: "Pause", exact: true }).click();
	await page.getByRole("button", { name: "Live", exact: true }).click();
	await expect
		.poll(() => api.requests(EventAdminService, "streamEvents").length)
		.toBeGreaterThan(streamsBeforeReconnect);
	for (const request of api.requests(EventAdminService, "listEvents")) expect(request.environmentId).toBe("");
	for (const request of api.requests(EventAdminService, "streamEvents")) expect(request.environmentId).toBe("");
});

test("live cluster arrivals refresh rows and counts with omitted default query fields", async () => {
	const api = inspectionApi();
	const entries = [
		{ id: "initial", title: "Cluster recovered", type: "cluster.recovered", occurredAt: timestampFromMs(at) },
	];
	const arrival = api.hold<{ events: typeof entries; cursor: string }>();
	const keepOpen = api.hold<{ events: typeof entries; cursor: string }>();
	api.on(EventAdminService, {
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
	await expect.poll(() => api.requests(EventAdminService, "streamEvents").length).toBeGreaterThan(0);
	const next = { id: "arrived", title: "Cluster degraded", type: "cluster.degraded", occurredAt: timestampFromMs(at) };
	entries.push(next);
	arrival.release({ events: [next], cursor: "arrival-cursor" });
	await expect.element(all).toMatchTextContent("2");
	await expect.element(page.getByRole("table", { name: "Events", exact: true })).toMatchTextContent("Cluster degraded");
});

test("cluster event search updates facet requests and displayed counts", async () => {
	const entries = [
		{
			id: "registry",
			title: "Registry unavailable",
			message: "Registry unavailable",
			type: "cluster.health_changed",
			occurredAt: timestampFromMs(at),
		},
		{
			id: "controller",
			title: "Controller restarted",
			message: "Controller restarted",
			type: "cluster.health_changed",
			occurredAt: timestampFromMs(at),
		},
	];
	const api = inspectionApi().on(EventAdminService, {
		listEvents(request) {
			const matching = entries.filter((entry) =>
				entry.message.toLowerCase().includes(request.filter?.query.toLowerCase() ?? ""),
			);
			return {
				events: matching,
				totalCount: matching.length,
				facets: [{ key: "type", values: [{ value: "cluster.health_changed", count: matching.length }] }],
			};
		},
		async *streamEvents() {},
	});
	await renderConsole(<SystemClusterEvents />, {
		api,
		route: `/system/clusters/${clusterId}/events?live=0`,
		path: "/system/clusters/:clusterId/events",
	});
	await page.getByRole("button", { name: "Event type", exact: true }).click();
	await expect.element(page.getByRole("option", { name: /^cluster.health_changed/ })).toMatchTextContent("2");
	await userEvent.keyboard("{Escape}");
	await page.getByRole("textbox", { name: "Search events", exact: true }).fill("registry");
	await expect
		.poll(() =>
			api
				.requests(EventAdminService, "listEvents")
				.some((request) => request.includeFacets && request.filter?.query === "registry"),
		)
		.toBe(true);
	await page.getByRole("button", { name: "Event type", exact: true }).click();
	await expect.element(page.getByRole("option", { name: /^cluster.health_changed/ })).toMatchTextContent("1");
});
