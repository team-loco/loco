import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { Team } from "@/pages/Team";
import { renderConsole } from "../fixture";
import { orgId, renderShell, shellApi, workspaceId } from "./controls-fixture";

test("opening Team again within the freshness window asks for the organization and workspaces once", async () => {
	const api = shellApi();
	const { router } = await renderShell("/org/org-1/team", api);
	await expect.element(page.getByRole("heading", { name: "Team", exact: true })).toBeVisible();
	await router.navigate("/tokens");
	await expect.element(page.getByRole("heading", { name: "Tokens", exact: true })).toBeVisible();
	await router.navigate("/org/org-1/team");
	await expect.element(page.getByRole("heading", { name: "Team", exact: true })).toBeVisible();
	const bodies = (list: readonly unknown[]) => list.map((request) => JSON.stringify(request));
	for (const sent of [
		bodies(api.requests(OrgService, "getOrg")),
		bodies(api.requests(WorkspaceService, "listOrgWorkspaces")),
	]) {
		expect(new Set(sent).size).toBe(sent.length);
	}
});

test("a first Team load with no remembered workspace asks for the picked workspace and its environments once", async () => {
	const api = shellApi().on(WorkspaceService, {
		getWorkspace: async () => {
			await new Promise((resolve) => setTimeout(resolve, 100));
			return { workspace: { id: workspaceId, orgId, name: "shared" } };
		},
	});
	localStorage.setItem("loco:active-org:v1", orgId);
	await renderConsole(
		<Routes>
			<Route path="/org/:orgId/team" element={<Team />} />
		</Routes>,
		{ api, route: `/org/${orgId}/team` },
	);
	await expect.element(page.getByRole("heading", { name: "Team", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(EnvironmentService, "listEnvironments").length).toBeGreaterThan(0);
	await new Promise((resolve) => setTimeout(resolve, 300));
	expect(api.requests(WorkspaceService, "getWorkspace")).toHaveLength(1);
	expect(api.requests(EnvironmentService, "listEnvironments")).toHaveLength(1);
});
