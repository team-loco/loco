import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService, type GetWorkspaceResponse } from "@gen/loco/workspace/v1/workspace_pb";
import { CreateScopeDialog, type ScopeKind } from "@/components/shell/CreateScopeDialog";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useWorkspace } from "@/hooks/useWorkspace";
import { useParams } from "react-router";
import { FakeApi, renderConsole } from "../fixture";

const ROLE = [Scope.READ, Scope.WRITE, Scope.ADMIN];

/** An installation where a member of org-1 creates org-2 and ws-2; the old page's workspace read hangs once asked again. */
function creatingApi() {
	const api = new FakeApi();
	const orgs = [{ id: "org-1", name: "acme" }];
	const workspaces = [{ id: "ws-1", orgId: "org-1", name: "shared" }];
	const grants = [
		{ entityType: EntityType.ORGANIZATION, entityId: "org-1", scope: Scope.READ },
		...ROLE.map((scope) => ({ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope })),
	];
	const slow = api.hold<GetWorkspaceResponse>();
	let created = false;
	return api
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Olivia Owner", email: "olivia@acme.test" } }) })
		.on(ConfigService, { getConfig: () => ({}) })
		.on(ClusterAdminService, {})
		.on(EnvironmentService, {
			listEnvironments: ({ workspaceId }) => ({
				environments: [{ id: `env-${workspaceId}`, workspaceId, name: "production", slug: "production" }],
			}),
		})
		.on(TokenService, { getScopes: () => ({ scopes: [...grants] }) })
		.on(OrgService, {
			listUserOrgs: ({ name }) => ({ orgs: orgs.filter((org) => name === "" || org.name === name) }),
			getOrg: ({ orgId }) => ({ organization: orgs.find((org) => org.id === orgId) }),
			getOrgLimits: () => ({}),
			createOrg: ({ name = "" }) => {
				orgs.push({ id: "org-2", name });
				grants.push(...ROLE.map((scope) => ({ entityType: EntityType.ORGANIZATION, entityId: "org-2", scope })));
				return { orgId: "org-2" };
			},
		})
		.on(WorkspaceService, {
			getWorkspace: async ({ workspaceId }) =>
				created && workspaceId === "ws-1"
					? await slow.response
					: { workspace: workspaces.find((workspace) => workspace.id === workspaceId) },
			listOrgWorkspaces: ({ orgId }) => ({ workspaces: workspaces.filter((workspace) => workspace.orgId === orgId) }),
			createWorkspace: ({ orgId, name }) => {
				created = true;
				workspaces.unshift({ id: "ws-2", orgId, name });
				grants.push(...ROLE.map((scope) => ({ entityType: EntityType.WORKSPACE, entityId: "ws-2", scope })));
				return { workspaceId: "ws-2" };
			},
		});
}

function WorkspacePage({ kind }: { kind: ScopeKind }) {
	const { orgId = "", workspaceId = "" } = useParams();
	const { workspace } = useWorkspace(orgId, workspaceId);
	const { holds } = useMyScopes();
	return (
		<>
			<h1>{workspace?.name}</h1>
			<p>{holds(orgId, workspaceId, Scope.ADMIN) ? "Admin here" : "No role here"}</p>
			{workspaceId === "ws-1" && <CreateScopeDialog kind={kind} onOpenChange={() => undefined} />}
		</>
	);
}

for (const { kind, button, heading, route } of [
	{ kind: "workspace", button: "Create workspace", heading: "billing", route: "/org/org-1/wks/ws-2" },
	{ kind: "org", button: "Create", heading: "default", route: "/org/org-2/wks/ws-2" },
] as const)
	test(`a new ${kind} opens with its creator's role while the old page still loads`, async () => {
		const { router } = await renderConsole(<WorkspacePage kind={kind} />, {
			api: creatingApi(),
			route: "/org/org-1/wks/ws-1",
			path: "/org/:orgId/wks/:workspaceId",
		});
		await expect.element(page.getByRole("heading", { name: "shared", includeHidden: true })).toBeInTheDocument();
		const seen: string[] = [];
		const watch = new MutationObserver(() => {
			seen.push(document.body.textContent);
		});
		watch.observe(document.body, { childList: true, characterData: true, subtree: true });
		const dialog = page.getByRole("dialog");
		await dialog.getByRole("textbox", { name: "Name", exact: true }).fill("billing");
		await dialog.getByRole("button", { name: button, exact: true }).click();
		await expect.element(page.getByRole("heading", { name: heading, exact: true })).toBeVisible();
		await expect.element(page.getByText("Admin here", { exact: true })).toBeVisible();
		watch.disconnect();
		expect(router.state.location.pathname).toBe(route);
		expect(seen.filter((text) => /not found|No role here/i.test(text))).toEqual([]);
	});
