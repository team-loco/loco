import { ActivityKind, ActivityService } from "@gen/loco/activity/v1/activity_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { AuditRecordSchema, AuditService } from "@gen/loco/audit/v1/audit_pb";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { onTestFinished } from "vitest";
import { page } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Activity } from "@/pages/Activity";
import { Audit } from "@/pages/Audit";
import { Resource } from "@/pages/Resource";
import { Dashboard } from "@/pages/Dashboard";
import { Resources } from "@/pages/Resources";
import { ServiceMap } from "@/pages/ServiceMap";

import { FakeApi, renderConsole } from "../fixture";
import { deploymentEvents } from "./activity-events";

export { deploymentBuckets, deploymentEvents } from "./activity-events";

export const desktop = [1280, 900] as const;
export const resourcesTable = () => page.getByRole("table", { name: "Services", exact: true });

export const longName = "responsive-resource-with-a-deliberately-long-name";
export const lastName = "responsive-second-resource";
export const resources = [longName, lastName].map((name, i) =>
	create(ResourceSchema, {
		id: `res-${String(i)}`,
		workspaceId: "wks-1",
		slug: name,
		name,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: { spec: { case: "service", value: { regions: { "us-ca-1": { enabled: true } } } } },
			},
		],
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: `dep-${String(i)}`,
						servingDeploymentId: `dep-${String(i)}`,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	}),
);

export const deployments = resources.map((resource, i) =>
	create(DeploymentSchema, {
		id: `dep-${String(i)}`,
		resourceId: resource.id,
		environmentId: "env-1",
		status: DeploymentStatus.RUNNING,
		createdAt: timestampFromMs(Date.now() - 3_600_000),
		startedAt: timestampFromMs(Date.now() - 3_600_000),
		placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
		spec: {
			spec: {
				case: "service",
				value: {
					build: { type: "image", image: "registry.example.com/responsive/application:production" },
					port: 8080,
					observability: { injectOtel: true, traceSampling: 100 },
					regions: { "us-ca-1": { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
				},
			},
		},
	}),
);
const records = resources.map((resource, i) =>
	create(AuditRecordSchema, {
		id: `audit-record-${String(i)}`,
		seq: BigInt(i + 1),
		action: "deployment.requested",
		outcome: "succeeded",
		orgId: "org-1",
		workspaceId: "wks-1",
		resourceId: resource.id,
		environmentId: "env-1",
		target: { type: "resource", id: resource.id, name: resource.name },
		principal: { type: "user", id: "user-1", name: "Application operator", email: "operator@acme.example.test" },
	}),
);
export const base = "/org/org-1/wks/wks-1";
export const views = {
	dashboard: { ui: <Dashboard />, route: base, path: "/org/:orgId/wks/:workspaceId", table: "Deployments" },
	resources: {
		ui: <Resources />,
		route: `${base}/resources`,
		path: "/org/:orgId/wks/:workspaceId/resources",
		table: "Services",
	},
	resource: {
		ui: <Resource />,
		route: `${base}/resource/res-0`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		table: "Deployments",
	},
	activity: {
		ui: <Activity />,
		route: `${base}/activity`,
		path: "/org/:orgId/wks/:workspaceId/activity",
		table: "Activity",
	},
	map: { ui: <ServiceMap />, route: `${base}/map`, path: "/org/:orgId/wks/:workspaceId/map", table: "" },
	audit: { ui: <Audit />, route: "/org/org-1/audit", path: "/org/:orgId/audit", table: "Audit events" },
};

export function dashboardApi() {
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
					entityType: EntityType.ORGANIZATION,
					entityId: "org-1",
					scope,
				})),
			}),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			listOrgMembers: () => ({ members: [] }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					resourceCount: resources.length,
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
			listOrgWorkspaces: () => ({ workspaces: [{ id: "wks-1", orgId: "org-1", name: "shared" }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" }],
			}),
			listServiceMapBoxes: () => ({}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				historyRetention: { events: { seconds: 604800n } },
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
			listWorkspaceResources: (request) => {
				const matching = resources.filter((r) => request.type === ResourceType.UNSPECIFIED || r.type === request.type);
				const found = request.query === "" ? matching : [];
				return { resources: found, totalCount: found.length, facets: request.includeFacets ? {} : undefined };
			},
			getResource: (request) => ({
				resource: resources.find((resource) =>
					request.key.case === "slugKey" ? resource.slug === request.key.value.slug : resource.id === request.key.value,
				),
			}),
			listEnvironmentProblems: () => ({}),
			getEnvironmentAllocation: () => ({}),
			getResourceEnv: () => ({}),
			listResourceAllocations: () => ({}),
			listResourceOutputs: () => ({}),
			listRegions: () => ({ regions: [] }),
		})
		.on(DomainService, { listAppDomains: () => ({}) })
		.on(DeploymentService, {
			createDeployment: () => ({}),
			listDeployments: (request) => ({
				deployments: deployments.filter(
					(deployment) => request.resourceId === "" || deployment.resourceId === request.resourceId,
				),
			}),
			getDeployment: (request) => ({
				deployment: deployments.find((deployment) => deployment.id === request.deploymentId),
			}),
			queryDeploymentBuckets: () => ({ buckets: [] }),
		})
		.on(ActivityService, {
			listActivity: (request) => ({
				events: request.kinds.includes(ActivityKind.DEPLOYMENT) ? deploymentEvents(deployments) : [],
			}),
			queryActivityBuckets: () => ({ buckets: [] }),
		})
		.on(BuildService, { listBuilds: () => ({}) })
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(ObservabilityService, {
			queryMetrics: () => ({ series: [] }),
			queryRequestMetrics: () => ({ buckets: [] }),
			queryServiceMap: () => ({}),
		})
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(AuditService, {
			listAudit: () => ({
				// Stamped per request: the page groups events by the day of its own clock.
				records: records.map((record) => ({ ...record, occurredAt: timestampFromMs(Date.now()) })),
				totalCount: records.length,
			}),
		});
	return api;
}

export async function setup(
	view: keyof typeof views = "dashboard",
	viewport: readonly [number, number] = [390, 844],
	api = dashboardApi(),
	search = "?env=production",
) {
	await page.viewport(viewport[0], viewport[1]);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});

	const target = views[view];
	const route = `${target.route}${search}`;
	return await renderConsole(target.ui, { api, route, path: target.path });
}

/** Opens the dashboard actions menu and chooses Customize. */
export async function startCustomizing() {
	await page.getByRole("button", { name: "Dashboard actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "Customize", exact: true }).click();
}
