import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EventSchema, EventService } from "@gen/loco/event/v1/event_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";

import { dashboardApi } from "../dashboard/dashboard-fixture";
export const base = "/org/org-1/wks/wks-1";
const deploymentId = "7c41e90a-31d2-4c8e-b5f6-0a9e8d7c6b5a";
export const message = "Back-off restarting app " + "layer-".repeat(40) + "0123456789abcdef".repeat(12);
function eventMessage(index: number) {
	if (index === 0) return message;
	if (index === 1) return "The service ran out of memory. Increase its memory limit or reduce memory usage.";
	if (index === 4) return "Build failed: package installation exited with code 1.";
	return "";
}
export const events = [
	"resource.degraded",
	"resource.degraded",
	"deployment.ready",
	"deployment.failed",
	"build.failed",
].map((type, i) =>
	create(EventSchema, {
		id: `event-${i}`,
		seq: BigInt(10 - i),
		type,
		orgId: "org-1",
		workspaceId: "wks-1",
		resourceId: "res-1",
		resourceName: "web",
		resourceSlug: "web",
		environmentId: "env-1",
		deploymentId: i === 0 || i === 2 ? deploymentId : "",
		producer: { type: "agent" },
		requestId: "req-events-ui",
		occurredAt: timestampFromMs(Date.now() - (i + 1) * 60000),
		title: [
			"Degraded in us-ca-1",
			"Degraded in us-ca-1",
			"Deploy ready in us-ca-1",
			"Deploy failed in us-ca-1",
			"Build failed",
		][i]!,
		severity: i < 2 ? "warning" : "normal",
		region: "us-ca-1",
		reason: i === 0 ? "restarting" : "out_of_memory",
		message: eventMessage(i),
		data: {
			region: "us-ca-1",
			environmentId: "env-1",
			...(i === 0 ? { exitCode: 2, restarts: 0, maxRestarts: 2 } : {}),
			...(i === 2 || i === 3 ? { deploymentId } : {}),
		},
	}),
);
export function eventsApi() {
	return dashboardApi()
		.on(ConfigService, {
			getConfig: () => ({
				historyRetention: { events: { seconds: 86400n } },
				countLimits: { logRetentionDays: 7, metricRetentionDays: 7, traceRetentionDays: 7 },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [{ id: "res-1", workspaceId: "wks-1", name: "web", slug: "web" }] }),
			getResource: () => ({ resource: { id: "res-1", workspaceId: "wks-1", name: "checkout", slug: "checkout" } }),
		})
		.on(EventService, {
			listEvents: (request) => {
				const { severities = [], regions = [] } = request.filter ?? {};
				return {
					events: events.filter(
						(event) =>
							(severities.length === 0 || severities.includes(event.severity)) &&
							(regions.length === 0 || regions.includes(event.region)),
					),
					totalCount: 5,
					facets: [
						{
							key: "region",
							values: [
								{ value: "us-ca-1", count: 3 },
								{ value: "us-va-1", count: 2 },
							],
						},
						{ key: "reason", values: [{ value: "restarting", count: 2 }] },
					],
				};
			},
			async *streamEvents() {},
		});
}
