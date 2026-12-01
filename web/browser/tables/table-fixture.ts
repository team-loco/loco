import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { AuditRecordSchema, AuditService } from "@gen/loco/audit/v1/audit_pb";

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

import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { FakeApi } from "../fixture";

export const longName = "checkout-payments-reconciliation-worker-eu";
const lastName = "api";
const resources = [longName, lastName].map((name, i) =>
	create(ResourceSchema, {
		id: `res-${String(i)}`,
		workspaceId: "wks-1",
		slug: name,
		name,
		type: ResourceType.SERVICE,
		createdBy: "user-1",
		createdAt: timestampFromMs(Date.now() - 3_600_000),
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

const deployments = resources.map((resource, i) =>
	create(DeploymentSchema, {
		id: `dep-${String(i)}`,
		resourceId: resource.id,
		resourceName: resource.name,
		environmentId: "env-1",
		status: DeploymentStatus.RUNNING,
		requestedBy: { id: "user-1", name: "Olivia Owner", type: "user" },
		createdAt: timestampFromMs(Date.now() - 3_600_000),
		placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
		spec: {
			spec: {
				case: "service",
				value: {
					build: { type: "image", image: "registry.example.com/responsive/application:production" },
					port: 8080,
					observability: { injectOtel: true },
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
		occurredAt: timestampFromMs(Date.now() - 60_000),
	}),
);
export const base = "/org/org-1/wks/wks-1";

export function tableApi() {
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Olivia Owner" } }) })
		.on(TokenService, {
			listTokens: () => ({
				tokens: [
					{
						name: "ci-deploy-checkout-payments-reconciliation",
						entityType: EntityType.ORGANIZATION,
						entityId: "org-1",
						createdBy: "user-1",
						expiresAt: timestampFromMs(Date.now() + 3_600_000),
						scopes: [],
					},
				],
			}),
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
					entityType: EntityType.SYSTEM,
					scope,
				})),
			}),
		})
		.on(OrgService, {
			listUserOrgs: () => ({
				orgs: [
					{ id: "org-1", name: "acme" },
					{ id: "org-beta", name: "beta" },
				],
				totalCount: 2,
			}),
			getOrg: () => ({ organization: { id: "org-1", name: "acme", ownerId: "user-1" } }),
			getOrgLimits: () => ({
				limits: { limits: { webhooksPerWorkspace: 10, tokensPerEntity: 20, expiredTokenRetentionDays: 30 }, usage: {} },
			}),
			listOrgMembers: () => ({ members: [{ user: { id: "user-1", name: "Olivia Owner" } }] }),
			listOrgPeople: () => ({
				people: [
					{
						person: {
							case: "member",
							value: { user: { id: "user-member", name: "Max Member" }, scopes: ["member"] },
						},
					},
				],
				totalCount: 2,
				memberCount: 2,
			}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
			listOrgWorkspaces: () => ({
				workspaces: [
					{ id: "wks-1", orgId: "org-1", name: "shared" },
					{ id: "wks-sibling", orgId: "org-1", name: "sibling" },
				],
				totalCount: 2,
			}),
			listWorkspaceMembers: () => ({ members: [{ userId: "user-1", userName: "Olivia Owner" }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "Production" },
					{ id: "env-staging", workspaceId: "wks-1", slug: "staging", name: "Staging EU West" },
				],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				countLimits: { tokensPerEntity: 20, orgsPerUser: 10 },
				historyRetention: { events: { seconds: 604800n }, buildImagesPerResource: 7 },
				systemRetentionDays: 7,
				serviceDefaults: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => ({
				resources: request.type === ResourceType.CRON ? [] : resources,
				totalCount: request.type === ResourceType.CRON ? 0 : 2,
			}),
			getResource: (request) => ({ resource: resources.find((resource) => resource.id === request.key.value) }),
			getEnvironmentAllocation: () => ({}),
			listOrgResources: () => ({
				resources: resources.map(({ id, name, slug, workspaceId }) => ({
					id,
					name,
					slug,
					workspaceId,
					orgId: "org-1",
				})),
			}),
			listResourceOutputs: () => ({ resources: [] }),
			getResourceEnv: () => ({ env: {} }),
			listRegions: () => ({ regions: [] }),
		})
		.on(DeploymentService, {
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
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(ObservabilityService, {
			queryMetrics: () => ({ series: [] }),
			queryRequestMetrics: () => ({ buckets: [] }),
			queryLogs: () => ({ entries: [] }),
		})
		.on(BuildService, {
			listBuilds: () => ({
				builds: [
					{
						id: "build-1",
						resourceId: "res-1",
						status: BuildStatus.SUCCEEDED,
						sourceType: "upload",
						requestedBy: { id: "user-1", name: "Olivia Owner", type: "user" },
						createdAt: timestampFromMs(Date.now() - 60_000),
						finishedAt: timestampFromMs(Date.now()),
					},
				],
				totalCount: 1,
			}),
		})
		.on(WebhookService, {
			listWebhooks: () => ({
				webhooks: [
					{
						id: "hook-1",
						url: "https://hooks.invalid/checkout/payments/reconciliation",
						eventTypes: ["resource.created"],
					},
				],
			}),
			listWebhookDeliveries: () => ({ deliveries: [] }),
		})
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(AuditService, { listAudit: () => ({ records, totalCount: records.length }) });
}
