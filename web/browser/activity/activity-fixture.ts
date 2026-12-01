import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EventSchema, EventService } from "@gen/loco/event/v1/event_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { TokenService, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";

import { FakeApi } from "../fixture";
export const base = "/org/org-1/wks/ws-1";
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
		workspaceId: "ws-1",
		resourceId: "res-1",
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
		data: { region: "us-ca-1", environmentId: "env-1", ...(i === 2 || i === 3 ? { deploymentId } : {}) },
	}),
);
export function eventsApi() {
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "owner", name: "Owner" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }) })
		.on(WorkspaceService, { getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "shared" } }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", name: "production", slug: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				historyRetention: { events: { seconds: 86400n } },
				countLimits: { logRetentionDays: 7, metricRetentionDays: 7, traceRetentionDays: 7 },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [{ id: "res-1", workspaceId: "ws-1", name: "web", slug: "web" }] }),
			getResource: () => ({ resource: { id: "res-1", workspaceId: "ws-1", name: "checkout", slug: "checkout" } }),
		})
		.on(EventService, {
			listEvents: (request) => ({
				events: request.query.includes("no-such")
					? []
					: events.filter((event) => !request.query.includes("@severity:warning") || event.severity === "warning"),
				totalCount: 5,
			}),
			async *streamEvents() {},
		});
}
