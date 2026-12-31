import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderShell, shellApi } from "./controls-fixture";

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
