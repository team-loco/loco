import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrganizationSchema, OrgLimitsSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { Settings } from "@/pages/Settings";
import { AuthProvider } from "@/auth/AuthProvider";
import { ContextProvider } from "@/context/ContextProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService, type ListOrgWorkspacesRequest } from "@gen/loco/workspace/v1/workspace_pb";
import { TokenService, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { FakeApi, renderApp } from "../fixture";

const countRequest = (request: ListOrgWorkspacesRequest) => request.pageSize === 1 && !request.hasResources;

async function renderOrgSettings(fails: (request: ListOrgWorkspacesRequest) => boolean) {
	const state = { failing: true };
	const api = new FakeApi()
		.on(ConfigService, { getConfig: () => ({}) })
		.on(OrgService, {
			getOrg: () => ({ organization: create(OrganizationSchema, { id: "org-1", name: "Acme" }) }),
			getOrgLimits: () => ({ limits: create(OrgLimitsSchema, {}) }),
			listOrgPeople: () => ({}),
			listOrgMembers: () => ({}),
		})
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(WorkspaceService, {
			listOrgWorkspaces: (request) => {
				if (state.failing && fails(request)) throw new ConnectError("Workspace lookup unavailable", Code.Unavailable);
				return { workspaces: [], totalCount: 0 };
			},
		});
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<ContextProvider>
					<Settings />
				</ContextProvider>
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: "/org/org-1/settings?scope=org", path: "/org/:orgId/settings" },
	);
	return state;
}

const deleteButton = () => page.getByRole("button", { name: "Delete organization", exact: true });

test("a failed resource check blocks deletion with its error until Retry succeeds", async () => {
	const state = await renderOrgSettings((request) => request.hasResources);
	await expect.element(page.getByText("Couldn’t check the workspaces")).toBeVisible();
	await expect.element(deleteButton()).toBeDisabled();
	await expect.element(page.getByText("Empty workspaces are deleted with it.")).not.toBeInTheDocument();

	state.failing = false;
	await page
		.getByRole("alert")
		.filter({ hasText: "Couldn’t check the workspaces" })
		.getByRole("button", { name: "Retry", exact: true })
		.click();
	await expect.element(page.getByText("Empty workspaces are deleted with it.")).toBeVisible();
	await expect.element(deleteButton()).toBeEnabled();
});

test("a failed workspace count is not worded as zero in the confirmation", async () => {
	await renderOrgSettings(countRequest);
	await expect.element(deleteButton()).toBeEnabled();
	await deleteButton().click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByText(/empty workspaces and all members/)).toBeVisible();
	await expect.element(dialog.getByText(/0 empty workspaces/)).not.toBeInTheDocument();
});

test("a workspace list that failed to load shows its error instead of No workspaces match", async () => {
	await renderOrgSettings((request) => request.pageSize !== 1 && !request.hasResources);
	await expect.element(page.getByText("Couldn’t load the workspaces")).toBeVisible();
	await expect.element(page.getByText("No workspaces match.")).not.toBeInTheDocument();
});
