import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { ObservabilityService, LogLevel, TraceStatus } from "@gen/loco/observability/v1/observability_pb";
import { EventSchema, EventService } from "@gen/loco/event/v1/event_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { ProblemSeverity, ResourceService, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { Resource } from "@/pages/Resource";
import { Observability } from "@/pages/Observability";
import { renderConsole } from "../fixture";
import { base, eventsApi } from "./activity-fixture";

function readerApi() {
	return eventsApi().on(TokenService, {
		getScopes: () => ({ scopes: [{ entityType: EntityType.RESOURCE, entityId: "res-1", scope: Scope.READ }] }),
	});
}
async function setupReader(api: ReturnType<typeof readerApi>, view: string) {
	await page.viewport(1280, 900);
	await renderConsole(<Observability />, {
		api,
		route: `${base}/observability?view=${view}&env=production&live=0`,
		path: "/org/:orgId/wks/:workspaceId/observability",
	});
}
test("resource readers render canned logs with the production environment and their readable scope", async () => {
	const stamp = timestampFromMs(Date.now() - 60000);
	const api = readerApi().on(ObservabilityService, {
		queryLogs: () => ({
			entries: [{ timestamp: stamp, level: LogLevel.INFO, body: "checkout order placed", resourceId: "res-1" }],
		}),
		queryLogBuckets: () => ({ buckets: [{ startTime: stamp, level: LogLevel.INFO, count: 1n }] }),
	});
	await setupReader(api, "logs");
	await expect.element(page.getByText("checkout order placed").first()).toBeVisible();
	for (const method of ["queryLogs", "queryLogBuckets"] as const) {
		expect(api.requests(ObservabilityService, method).length).toBeGreaterThan(0);
		for (const request of api.requests(ObservabilityService, method))
			expect(request.scope).toMatchObject({ workspaceId: "wks-1", environmentId: "env-1", resourceIds: ["res-1"] });
	}
});
test("resource readers render canned metrics with the production environment and their readable scope", async () => {
	const api = readerApi().on(ObservabilityService, {
		queryMetrics: () => ({
			series: [{ resourceId: "res-1", points: [{ timestamp: timestampFromMs(Date.now() - 60000), value: 0.25 }] }],
		}),
	});
	await setupReader(api, "metrics");
	await expect.element(page.getByRole("heading", { name: "Metrics", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBeGreaterThan(0);
	for (const request of api.requests(ObservabilityService, "queryMetrics"))
		expect(request).toMatchObject({
			scope: { workspaceId: "wks-1", environmentId: "env-1", resourceIds: [] },
			readableResources: true,
		});
});
test("resource readers render canned traces with the production environment and their readable scope", async () => {
	const api = readerApi().on(ObservabilityService, {
		listTraces: () => ({
			totalCount: 1n,
			summaries: [
				{
					traceId: "0af7651916cd43dd8448eb211c80319c",
					rootSpanName: "POST /api/checkout",
					serviceName: "checkout",
					startTime: timestampFromMs(Date.now() - 60000),
					durationNanos: 12000000n,
					status: TraceStatus.OK,
					spanCount: 1n,
					resourceId: "res-1",
				},
			],
		}),
		queryTraceBuckets: () => ({
			buckets: [],
			total: { traceCount: 1n, p50DurationNanos: 12000000n, p95DurationNanos: 12000000n },
		}),
	});
	await setupReader(api, "traces");
	await expect.element(page.getByText("POST /api/checkout").first()).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").length).toBeGreaterThan(0);
	for (const request of api.requests(ObservabilityService, "listTraces"))
		expect(request.scope).toMatchObject({ workspaceId: "wks-1", environmentId: "env-1", resourceIds: ["res-1"] });
});

test("runtime events keep diagnostics and exclude deployments whose data names another environment", async () => {
	const stamp = timestampFromMs(Date.now() - 60000);
	const api = eventsApi().on(EventService, {
		listEvents: () => ({
			totalCount: 3,
			events: [
				create(EventSchema, {
					id: "backoff",
					seq: 3n,
					type: "resource.degraded",
					resourceId: "res-1",
					environmentId: "env-1",
					title: "Degraded in us-ca-1",
					message: "Back-off restarting failed container",
					occurredAt: stamp,
				}),
				create(EventSchema, {
					id: "rollout",
					seq: 2n,
					type: "deployment.created",
					resourceId: "res-1",
					title: "Deploy created",
					occurredAt: stamp,
					data: { environmentId: "env-1" },
				}),
				create(EventSchema, {
					id: "other",
					seq: 1n,
					type: "deployment.failed",
					resourceId: "res-1",
					title: "Deploy failed",
					occurredAt: stamp,
					data: { environmentId: "other-environment" },
				}),
			],
		}),
	});
	await renderConsole(<Observability />, {
		api,
		route: `${base}/observability?view=events&env=production&live=0`,
		path: "/org/:orgId/wks/:workspaceId/observability",
	});
	expect(
		api.requests(EventService, "listEvents").map((r) => ({ environmentId: r.environmentId, pageSize: r.pageSize })),
	).toContainEqual({ environmentId: "env-1", pageSize: 25 });
	await expect.element(page.getByText("Back-off restarting failed container").first()).toBeVisible();
	await expect.element(page.getByText("Deploy created", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Deploy failed", { exact: true })).not.toBeInTheDocument();
});

test("a scoped unavailable resource still renders its last log lines", async () => {
	const api = eventsApi()
		.on(TokenService, {
			getScopes: () => ({ scopes: [{ entityType: EntityType.RESOURCE, entityId: "res-1", scope: Scope.READ }] }),
		})
		.on(ConfigService, {
			getConfig: () => ({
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
				resource: {
					id: "res-1",
					workspaceId: "wks-1",
					name: "checkout",
					slug: "checkout",
					environments: [{ environmentId: "env-1" }],
					environmentStatuses: [
						{
							environmentId: "env-1",
							status: ResourceStatus.UNAVAILABLE,
							regions: [
								{
									region: "us-ca-1",
									status: ResourceStatus.UNAVAILABLE,
									problemSeverity: ProblemSeverity.ERROR,
									desiredReplicas: 1,
									message: "Back-off restarting failed container",
								},
							],
						},
					],
				},
			}),
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments: [] }) })
		.on(ObservabilityService, {
			queryLogs: () => ({
				entries: [
					{
						timestamp: timestampFromMs(Date.now() - 60000),
						level: LogLevel.INFO,
						body: "checkout order placed",
						resourceId: "res-1",
						resourceAttributes: { "loco.region": "us-ca-1" },
					},
				],
			}),
			queryMetrics: () => ({}),
		});
	await renderConsole(<Resource />, {
		api,
		route: `${base}/resource/res-1?env=production`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
	});
	await expect.element(page.getByLabelText("Last log lines in us-ca-1")).toMatchTextContent("checkout order placed");
});
