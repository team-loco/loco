import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { SystemOrgDetail } from "@/pages/system/OrgDetail";
import { Resources } from "@/pages/Resources";
import { renderApp } from "../fixture";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { ProtectedLayout } from "@/components/layout/ProtectedLayout";
import { Toaster } from "@/components/design/Sonner";
import { systemApi } from "./system-fixture";

test("workspace allocation sorting resets paging and resource search preserves workspace build totals", async () => {
	const api = systemApi(Scope.ADMIN)
		.on(OrgService, {
			getOrg: () => ({ organization: { id: "org-1", name: "acme" } }),
			getOrgLimits: () => ({}),
			listOrgMembers: () => ({ members: [] }),
		})
		.on(WorkspaceService, { getWorkspace: () => ({ workspace: { id: "ws-0", orgId: "org-1", name: "shared" } }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({ environments: [{ id: "env-1", name: "production", slug: "production" }] }),
		})
		.on(ConfigService, { getConfig: () => ({}) })
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(ObservabilityService, { queryMetrics: () => ({}), queryRequestMetrics: () => ({}) })
		.on(ClusterAdminService, {
			listWorkspaceAllocations: (request) => {
				let workspaces = Array.from({ length: 31 }, (_, i) => ({
					workspaceId: `ws-${i}`,
					orgId: "org-1",
					name: i === 0 ? "shared" : `Workspace ${String(i).padStart(4, "0")}`,
					resourceCount: 1,
					cpuMillicores: BigInt(1000 - i),
					memoryBytes: BigInt(i + 1) * 1024n ** 2n,
				}));
				workspaces = workspaces.filter((w) => w.name.toLowerCase().includes(request.query.toLowerCase()));
				const key = request.memory ? "memoryBytes" : "cpuMillicores";
				workspaces = workspaces.toSorted((a, b) => Number(a[key] - b[key]) * (request.ascending ? 1 : -1));
				return {
					workspaces: workspaces.slice(request.page * 25, request.page * 25 + 25),
					totalCount: workspaces.length,
					coverage: { reportingClusters: 1, missingClusters: 1 },
				};
			},
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => ({
				resources:
					request.query || request.type === ResourceType.CRON
						? []
						: [
								{
									id: "res-0",
									workspaceId: "ws-0",
									name: "capacity-api",
									slug: "capacity-api",
									type: ResourceType.SERVICE,
								},
							],
				totalCount: request.query ? 0 : 1,
			}),
			listResourceAllocations: (request) => ({
				workspaceId: request.workspaceId,
				environmentId: request.environmentId,
				resources: request.resourceIds.length
					? [{ resourceId: "res-0", cpuMillicores: 125n, memoryBytes: 64n * 1024n ** 2n }]
					: [],
				workspaceBuildCpuMillicores: 300n,
				workspaceBuildMemoryBytes: 128n * 1024n ** 2n,
				coverage: { reportingClusters: 1, missingClusters: 1 },
			}),
		});
	await page.viewport(1280, 900);
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<Routes>
					<Route
						path="system/orgs/:orgId"
						element={
							<ProtectedLayout>
								<SystemOrgDetail />
							</ProtectedLayout>
						}
					/>
					<Route
						path="org/:orgId/wks/:workspaceId/resources"
						element={
							<ProtectedLayout>
								<Resources />
							</ProtectedLayout>
						}
					/>
				</Routes>
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: "/system/orgs/org-1" },
	);
	const workspaces = page.getByRole("region", { name: "Workspaces", exact: true });
	const table = workspaces.getByRole("table", { name: "Workspaces", exact: true });
	await expect.element(table.getByRole("row")).toHaveLength(26);
	await expect.element(table.getByRole("row").nth(1)).toMatchTextContent("shared");
	await expect.element(workspaces).toMatchTextContent("Partial reservations");
	await workspaces.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(table.getByRole("row")).toHaveLength(7);
	await table.getByRole("columnheader", { name: "Reserved memory", exact: true }).getByRole("button").click();
	await expect.poll(() => api.requests(ClusterAdminService, "listWorkspaceAllocations").at(-1)?.page).toBe(0);
	await expect.element(table.getByRole("row")).toHaveLength(26);
	const request = api.requests(ClusterAdminService, "listWorkspaceAllocations").at(-1)!;
	expect(request.memory).toBe(true);
	expect(request.ascending).toBe(true);
	await expect.element(table.getByRole("row").nth(1)).toMatchTextContent("shared");
	await expect.element(table.getByRole("row").nth(2)).toMatchTextContent("Workspace 0001");
	const search = workspaces.getByRole("textbox", { name: "Search workspaces", exact: true });
	await expect.element(search).toHaveAttribute("maxlength", "200");
	await search.fill("Workspace 0030");
	await expect.element(table.getByRole("row")).toHaveLength(2);
	await expect.element(table.getByRole("row").nth(1)).toMatchTextContent("Workspace 0030");
	await search.fill("shared");
	await expect.element(table.getByRole("row")).toHaveLength(2);
	await table.getByRole("link", { name: "shared", exact: true }).click();
	const resources = page.getByRole("table", { name: "Resources", exact: true });
	await expect.element(resources.getByRole("columnheader", { name: "Configured size", exact: true })).toBeVisible();
	const row = resources.getByRole("row").filter({ hasText: "capacity-api" });
	await expect.element(row).toMatchTextContent("0.125 vCPU");
	await expect.element(row).toMatchTextContent("64 MiB");
	await expect.element(row).not.toMatchTextContent("Workspace builds");
	const builds = () => document.querySelector('[data-slot="workspace-builds"]')?.textContent;
	await expect.poll(builds).toBe("Workspace builds 0.3 vCPU · 128 MiB");
	const allocationRequests = () => api.requests(ResourceService, "listResourceAllocations");
	expect(allocationRequests().at(-1)).toMatchObject({
		workspaceId: "ws-0",
		environmentId: "env-1",
		resourceIds: ["res-0"],
		pageSize: 1,
	});
	const beforeSearch = allocationRequests().length;
	await page.getByPlaceholder("Search name, image, version").fill("no-such-resource");
	await expect.element(resources.getByRole("link", { name: "capacity-api", exact: true })).not.toBeInTheDocument();
	await expect.poll(() => allocationRequests().length).toBeGreaterThan(beforeSearch);
	expect(allocationRequests().at(-1)).toMatchObject({
		workspaceId: "ws-0",
		environmentId: "env-1",
		resourceIds: [],
		pageSize: 1,
	});
	await expect.poll(builds).toBe("Workspace builds 0.3 vCPU · 128 MiB");
});
