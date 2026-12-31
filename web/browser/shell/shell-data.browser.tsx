import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { PreviewService } from "@gen/loco/preview/v1/preview_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { Link, Route, Routes } from "react-router";

import { AuthProvider } from "@/auth/AuthProvider";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import { Previews } from "@/pages/Previews";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { FakeApi, renderApp } from "../fixture";

const base = "/org/org-1/wks/ws-1";

async function setup() {
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "owner", name: "Olivia Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
					entityType: EntityType.ORGANIZATION,
					entityId: "org-1",
					scope,
				})),
			}),
		})
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "shared" } }),
			listOrgWorkspaces: () => ({ workspaces: [{ id: "ws-1", orgId: "org-1", name: "shared" }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" }],
			}),
		})
		.on(ConfigService, { getConfig: () => ({ serviceDefaults: { cpu: "100m", memory: "128Mi" } }) })
		.on(PreviewService, { listPreviews: () => ({ previews: [] }) });
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Routes>
					<Route element={<ProtectedRoute />}>
						<Route
							path="/org/:orgId/wks/:workspaceId/previews"
							element={
								<>
									<Previews />
									<Link to={`${base}/other`}>Go to other</Link>
								</>
							}
						/>
						<Route
							path="/org/:orgId/wks/:workspaceId/other"
							element={
								<>
									<h1>Other page</h1>
									<Link to={`${base}/previews`}>Go to previews</Link>
								</>
							}
						/>
					</Route>
				</Routes>
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: `${base}/previews` },
	);
	return api;
}

const previews = () => page.getByRole("heading", { name: "Previews" });

test("a page reading the workspace the shell already loaded does not request it again within a minute", async () => {
	const api = await setup();
	await expect.element(previews()).toBeVisible();
	await page.getByRole("link", { name: "Go to other" }).click();
	await expect.element(page.getByRole("heading", { name: "Other page" })).toBeVisible();
	await page.getByRole("link", { name: "Go to previews" }).click();
	await expect.element(previews()).toBeVisible();
	expect(api.requests(WorkspaceService, "getWorkspace")).toHaveLength(1);
});

test("a workspace older than a minute is requested again when a page opens", async () => {
	vi.useFakeTimers({ toFake: ["Date"], now: Date.now() });
	const api = await setup();
	await expect.element(previews()).toBeVisible();
	await page.getByRole("link", { name: "Go to other" }).click();
	await expect.element(page.getByRole("heading", { name: "Other page" })).toBeVisible();
	vi.setSystemTime(Date.now() + 61_000);
	await page.getByRole("link", { name: "Go to previews" }).click();
	await expect.element(previews()).toBeVisible();
	await expect.poll(() => api.requests(WorkspaceService, "getWorkspace").length).toBe(2);
	vi.useRealTimers();
});
