import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";

import { FakeApi, renderConsole } from "../fixture";

const ORG = "01890000-0000-7000-8000-000000000011";
const WORKSPACE = "01890000-0000-7000-8000-000000000021";

function elevationRequired(): ConnectError {
	return new ConnectError("permission denied: elevate your system role", Code.PermissionDenied, undefined, [
		{ desc: ErrorInfoSchema, value: create(ErrorInfoSchema, { reason: "ELEVATION_REQUIRED", domain: "loco.admin" }) },
	]);
}

test("an unelevated operator's workspace keeps the elevate prompt while its lookups refetch", async () => {
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "operator", name: "Rae Reader" } }) })
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [] }),
			getOrg: () => {
				throw elevationRequired();
			},
		})
		.on(WorkspaceService, {
			getWorkspace: () => {
				throw elevationRequired();
			},
		})
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.READ }] }) })
		.on(ConfigService, { getConfig: () => ({}) });
	let mounts = 0;
	function Page() {
		mounts += 1;
		return <h1>Workspace page</h1>;
	}
	const { queryClient } = await renderConsole(<Page />, {
		api,
		route: `/org/${ORG}/wks/${WORKSPACE}`,
		path: "/org/:orgId/wks/:workspaceId",
	});
	const prompt = page.getByRole("heading", { name: "Elevate to open this organization", exact: true });
	await expect.element(prompt).toBeVisible();
	const lookups = api.requests(OrgService, "getOrg").length + api.requests(WorkspaceService, "getWorkspace").length;
	await queryClient.refetchQueries();
	expect(
		api.requests(OrgService, "getOrg").length + api.requests(WorkspaceService, "getWorkspace").length,
	).toBeGreaterThan(lookups);
	await expect.element(prompt).toBeVisible();
	expect(mounts).toBe(0);
});
