import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentSchema, DeploymentService, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";

import { FakeApi } from "../fixture";

export const orgId = "org-acme-12345678";
export const workspaceId = "wks-shared";
export const environmentId = "env-production";
export const base = `/org/${orgId}/wks/${workspaceId}`;
const catalogId = "res-catalog";
const deployment = create(DeploymentSchema, {
	id: "dep-catalog",
	resourceId: catalogId,
	environmentId,
	createdAt: timestampFromMs(Date.now() - 3_600_000),
	placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
	spec: {
		spec: {
			case: "service",
			value: {
				build: { type: "image", image: "example.invalid/app:1" },
				port: 8080,
				observability: { injectOtel: true },
				regions: { "us-ca-1": { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
			},
		},
	},
});
export const resources = ["controls-pilot", "controls-alpha", "controls-zeta"].map((name, i) =>
	create(ResourceSchema, {
		id: i === 0 ? catalogId : `res-${String(i)}`,
		workspaceId,
		name,
		slug: name,
		environmentStatuses: [
			{
				environmentId,
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: i === 0 ? deployment.id : `dep-${i}`,
						servingDeploymentId: i === 0 ? deployment.id : `dep-${i}`,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	}),
);

export function shellApi() {
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-owner", name: "Owner" } }) })
		.on(TokenService, {
			listTokens: () => ({ tokens: [] }),
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].flatMap((scope) => [
					{ entityType: EntityType.USER, entityId: "user-owner", scope },
					{
						entityType: EntityType.ORGANIZATION,
						entityId: orgId,
						scope,
					},
				]),
			}),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: orgId, name: "acme" }] }),
			getOrg: () => ({ organization: { id: orgId, name: "acme" } }),
			getOrgLimits: () => ({ limits: { limits: { tokensPerEntity: 20, expiredTokenRetentionDays: 30 } } }),
			listOrgMembers: () => ({ members: [] }),
			listOrgPeople: () => ({ people: [] }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: workspaceId, orgId, name: "shared" } }),
			listOrgWorkspaces: () => ({ workspaces: [{ id: workspaceId, orgId, name: "shared" }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: environmentId, workspaceId, name: "production", slug: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				countLimits: { tokensPerEntity: 20, orgsPerUser: 10 },
				serviceDefaults: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 },
				systemRetentionDays: 7,
				historyRetention: { events: { seconds: 604800n } },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const matching = resources.filter((resource) => resource.name.includes(request.query));
				return { resources: matching, totalCount: matching.length };
			},
			listOrgResources: (req) => ({
				resources: resources
					.filter((resource) => resource.name.includes(req.query))
					.map(({ id, name, slug }) => ({ id, name, slug, workspaceId, orgId })),
			}),
			getEnvironmentAllocation: () => ({}),
			listResourceAllocations: () => ({}),
			listRegions: () => ({ regions: [] }),
			getResource: () => ({ resource: resources[0] }),
			listResourceOutputs: () => ({ resources: [] }),
			getResourceEnv: () => ({ env: {} }),
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [deployment] }),
			getDeployment: () => ({ deployment }),
		})
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) });
}
