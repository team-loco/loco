import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { orgId, renderShell, shellApi, workspaceId } from "./controls-fixture";

const orgs = [
	{ id: orgId, name: "acme" },
	{ id: "org-slow", name: "slow" },
	{ id: "org-fast", name: "fast" },
];

async function choose(name: string) {
	await page.getByTitle("Switch organization", { exact: true }).click();
	await page.getByRole("menuitem", { name, exact: true }).click();
}

test("the organization chosen last opens, even when an earlier choice answers after it", async () => {
	const api = shellApi().on(OrgService, { listUserOrgs: () => ({ orgs }) });
	const slow = api.hold<{ workspaces: [] }>();
	const fast = api.hold<{ workspaces: [] }>();
	const held = new Map([
		["org-slow", slow],
		["org-fast", fast],
	]);
	api.on(WorkspaceService, {
		listOrgWorkspaces: async (request) =>
			(await held.get(request.orgId)?.response) ?? { workspaces: [{ id: workspaceId, orgId, name: "shared" }] },
	});
	const { router } = await renderShell(undefined, api);
	await choose("slow");
	await choose("fast");
	const asked = () => api.requests(WorkspaceService, "listOrgWorkspaces").map((request) => request.orgId);
	await expect.poll(asked).toContain("org-fast");
	const visited: string[] = [];
	router.subscribe(({ location }) => visited.push(location.pathname));
	slow.release({ workspaces: [] });
	await new Promise((resolve) => setTimeout(resolve, 100));
	fast.release({ workspaces: [] });
	await expect.poll(() => visited).toContain("/org/org-fast/team");
	expect(visited).not.toContain("/org/org-slow/team");
});

test("leaving for another page drops an organization that is still opening", async () => {
	const api = shellApi().on(OrgService, { listUserOrgs: () => ({ orgs }) });
	const slow = api.hold<{ workspaces: [] }>();
	api.on(WorkspaceService, {
		listOrgWorkspaces: async (request) =>
			request.orgId === "org-slow" ? await slow.response : { workspaces: [{ id: workspaceId, orgId, name: "shared" }] },
	});
	const { router } = await renderShell(undefined, api);
	await choose("slow");
	await expect
		.poll(() => api.requests(WorkspaceService, "listOrgWorkspaces").map((request) => request.orgId))
		.toContain("org-slow");
	await page.getByRole("link", { name: "Resources", exact: true }).click();
	await expect.element(page.getByRole("heading", { level: 1, name: "Resources" })).toBeVisible();
	slow.release({ workspaces: [] });
	await new Promise((resolve) => setTimeout(resolve, 200));
	expect(router.state.location.pathname).toBe(`/org/${orgId}/wks/${workspaceId}/resources`);
});

test("an organization that cannot be opened says so", async () => {
	const api = shellApi()
		.on(OrgService, { listUserOrgs: () => ({ orgs }) })
		.on(WorkspaceService, {
			listOrgWorkspaces: (request) => {
				if (request.orgId === "org-slow") throw new ConnectError("workspaces are down", Code.Unavailable);
				return { workspaces: [{ id: workspaceId, orgId, name: "shared" }] };
			},
		});
	await renderShell(undefined, api);
	await choose("slow");
	await expect.element(page.getByText("workspaces are down", { exact: false })).toBeVisible();
});
