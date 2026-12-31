import { Route, Routes } from "react-router";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Dashboard } from "@/pages/Dashboard";
import { Resources } from "@/pages/Resources";
import { Resource } from "@/pages/Resource";
import { Settings } from "@/pages/Settings";
import { Team } from "@/pages/Team";
import { Tokens } from "@/pages/Tokens";
import { Webhooks } from "@/pages/Webhooks";
import { renderConsole } from "../fixture";
import { dashboardApi, deployments } from "../dashboard/dashboard-fixture";
import { resources } from "../observability/controls-fixture";

export { resources };
export const orgId = "org-1";
export const workspaceId = resources[0]!.workspaceId;
export const environmentId = "env-production";
export const base = `/org/${orgId}/wks/${workspaceId}`;

export function shellApi() {
	const deployment = {
		...deployments[0]!,
		resourceId: resources[0]!.id,
		environmentId,
	};
	return dashboardApi()
		.on(TokenService, {
			listTokens: () => ({ tokens: [] }),
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].flatMap((scope) => [
					{ entityType: EntityType.USER, entityId: "user-1", scope },
					{ entityType: EntityType.ORGANIZATION, entityId: orgId, scope },
				]),
			}),
		})
		.on(OrgService, {
			getOrg: () => ({ organization: { id: orgId, name: "acme" } }),
			getOrgLimits: () => ({
				limits: {
					limits: { tokensPerEntity: 20, expiredTokenRetentionDays: 30 },
				},
			}),
			listOrgPeople: () => ({ people: [] }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: workspaceId,
					orgId,
					name: "shared",
					resourceCount: resources.length,
				},
			}),
			listOrgWorkspaces: () => ({
				workspaces: [{ id: workspaceId, orgId, name: "shared" }],
			}),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{
						id: environmentId,
						workspaceId,
						name: "production",
						slug: "production",
					},
				],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				countLimits: { tokensPerEntity: 20, orgsPerUser: 10 },
				systemRetentionDays: 7,
				historyRetention: { events: { seconds: 604800n } },
			}),
		})
		.on(ResourceService, {
			listEnvironmentProblems: () => ({}),
			listWorkspaceResources: (req) => {
				const matching = resources.filter(
					(resource) =>
						resource.name.includes(req.query) && (req.type === ResourceType.UNSPECIFIED || resource.type === req.type),
				);
				return { resources: matching, totalCount: matching.length };
			},
			listOrgResources: (req) => ({
				resources: resources
					.filter((resource) => resource.name.includes(req.query))
					.map(({ id, name, slug }) => ({
						id,
						name,
						slug,
						workspaceId,
						orgId,
					})),
			}),
			getResource: () => ({ resource: resources[0] }),
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [deployment] }),
			getDeployment: () => ({ deployment }),
		});
}

export async function renderShell(route = `${base}?env=production`, api = shellApi()) {
	await page.viewport(1280, 900);
	localStorage.setItem("loco:active-org:v1", orgId);
	localStorage.setItem("loco:active-workspace:v1", workspaceId);
	history.replaceState(null, "", route);
	return await renderConsole(
		<Routes>
			<Route path="/tokens" element={<Tokens />} />
			<Route path="/org/:orgId/wks/:workspaceId" element={<Dashboard />} />
			<Route path="/org/:orgId/wks/:workspaceId/resources" element={<Resources />} />
			<Route path="/org/:orgId/wks/:workspaceId/resource/:resourceId" element={<Resource />} />
			<Route path="/org/:orgId/wks/:workspaceId/settings" element={<Settings />} />
			<Route path="/org/:orgId/settings" element={<Settings />} />
			<Route path="/org/:orgId/wks/:workspaceId/webhooks" element={<Webhooks />} />
			<Route path="/org/:orgId/team" element={<Team />} />
		</Routes>,
		{ api, route, path: "*" },
	);
}
