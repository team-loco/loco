import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	ObservabilityService,
	LogBucketGroup,
	LogEntrySchema,
	LogLevel,
	type LogEntry,
} from "@gen/loco/observability/v1/observability_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { page } from "vitest/browser";
import { renderTraces, traceApi } from "./trace-fixture";

export const resources = ["controls-pilot", "controls-alpha", "controls-zeta"].map((name, i) =>
	create(ResourceSchema, {
		id: `controls-${i}`,
		workspaceId: "ws-1",
		name,
		slug: name,
		type: ResourceType.SERVICE,
		domains: i === 0 ? [{ domain: "pilot.apps.example.test", environmentId: "env-production" }] : [],
		environmentStatuses: [
			{
				environmentId: "env-production",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: `dep-${i}`,
						servingDeploymentId: `dep-${i}`,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	}),
);
export const pilot = resources[0]!;
const now = Date.now();
export const stamp = (ago = 0) => timestampFromMs(now - ago);
const levels = [LogLevel.INFO, LogLevel.WARN, LogLevel.ERROR, LogLevel.DEBUG];
export const regions = ["us-ca-1", "us-va-1", "eu-de-1", "ap-sg-1"];
export const entries = Array.from({ length: 18 }, (_, i) =>
	create(LogEntrySchema, {
		timestamp: stamp((i * 13 + 1) * 1000),
		level: levels[i % levels.length]!,
		body: `Request completed (${i + 1})`,
		resourceId: pilot.id,
		resourceAttributes: { "cloud.region": "us-ca-1" },
	}),
);
export const points = [50, 30, 10].map((minute, i) => ({
	timestamp: stamp(minute * 60_000),
	value: [0.25, 0.55, 0.35][i]!,
}));

export function controlsApi() {
	const { api } = traceApi();
	api.on(WorkspaceService, {
		getWorkspace: () => ({
			workspace: { id: "ws-1", name: "shared", effectiveRetention: { logDays: 1, metricDays: 1, traceDays: 1 } },
		}),
	});
	api.on(ResourceService, {
		listWorkspaceResources: () => ({
			resources,
			totalCount: resources.length,
			facets: { regions: regions.map((region) => ({ region, count: 1 })) },
		}),
		getResource: (req) => ({
			resource: resources.find((resource) => req.key.case === "slugKey" && resource.slug === req.key.value.slug),
		}),
	});
	api.on(ObservabilityService, {
		queryLogs: () => ({ entries }),
		queryLogBuckets: (req) => {
			const width = BigInt(req.params!.intervalSeconds);
			const startTime = { seconds: (req.params!.endTime!.seconds / width) * width };
			if (req.params!.groupBy === LogBucketGroup.RESOURCE)
				return { buckets: [{ startTime, resourceId: pilot.id, count: 647n }] };
			return { buckets: levels.map((level, i) => ({ startTime, level, count: [10005n, 2n, 3n, 4n][i]! })) };
		},
		queryMetrics: () => ({ series: [{ resourceId: pilot.id, points }] }),
		queryRequestMetrics: () => ({ buckets: [] }),
		async *tailLogs() {},
	});
	return api;
}

export function withLogs(logs: LogEntry[]) {
	return controlsApi().on(ObservabilityService, { queryLogs: () => ({ entries: logs }) });
}

export async function renderControls(api = controlsApi(), query = "&view=logs&live=0") {
	await page.viewport(1280, 900);
	return await renderTraces(api, query);
}
