import { Route, Routes } from "react-router";
import { create } from "@bufbuild/protobuf";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { TokenService, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { DeploymentService, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentStatusSchema, ResourceService, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { Resource } from "@/pages/Resource";
import { renderConsole } from "../fixture";
import { settingsFixture, WEST } from "../settings/settings-fixture";

const base = "/org/org-1/wks/ws-1";
export function resourceFixture(regions = [WEST]) {
	const fixture = settingsFixture({ publicAccess: true, regions });
	const { api, state } = fixture;
	const deployment = state.deployments[0]!;
	deployment.createdAt = timestampFromMs(Date.now() - 30.5 * 60_000);
	deployment.startedAt = timestampFromMs(Date.now() - 10.5 * 60_000);
	deployment.placements[0]!.startedAt = deployment.startedAt;
	deployment.placements[0]!.status = PlacementStatus.RUNNING;
	state.resource.description = "Ranks products for each shopper";
	state.resource.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: "env-1",
			environmentSlug: "production",
			status: ResourceStatus.HEALTHY,
			regions: [
				{
					region: WEST,
					deploymentId: deployment.id,
					servingDeploymentId: deployment.id,
					lastGoodDeploymentId: "",
					status: ResourceStatus.HEALTHY,
					desiredReplicas: 1,
					readyReplicas: 1,
					replicas: [],
				},
			],
		}),
	];
	api
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(TokenService, {
			getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" }],
			}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "shared" } }),
			listOrgWorkspaces: () => ({ workspaces: [{ id: "ws-1", orgId: "org-1", name: "shared" }] }),
		})
		.on(DomainService, { listAppDomains: () => ({ appDomains: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			getOrg: () => ({ organization: { id: "org-1", name: "acme" } }),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [state.resource] }),
			getEnvironmentAllocation: () => ({}),
		})
		.on(DeploymentService, {
			getDeployment: ({ deploymentId }) => ({
				deployment: state.deployments.find((candidate) => candidate.id === deploymentId),
			}),
		})
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} });
	return fixture;
}

export async function renderResource(fixture: ReturnType<typeof resourceFixture>, query = "") {
	return await renderConsole(
		<Routes>
			<Route path="resource/:resourceId" element={<Resource />} />
			<Route path="resources" element={<h1>Resources destination</h1>} />
			<Route path="secrets" element={<h1>Secrets destination</h1>} />
		</Routes>,
		{
			api: fixture.api,
			route: `${base}/resource/res-1?env=production${query}`,
			path: "/org/:orgId/wks/:workspaceId/*",
		},
	);
}
