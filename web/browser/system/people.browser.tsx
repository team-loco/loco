import { Code, ConnectError } from "@connectrpc/connect";
import { SystemRole, SystemRoleService } from "@gen/loco/admin/v1/admin_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService, UserStatus } from "@gen/loco/user/v1/user_pb";
import { Route, Routes } from "react-router";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { SystemOperators } from "@/pages/system/Operators";
import { SystemUsers } from "@/pages/system/Users";
import { FakeApi, renderConsole } from "../fixture";

function peopleApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "admin", name: "Ada Admin" } }),
			listUsers: () => ({
				users: [{ id: "guest", name: "Gus Guest", email: "guest@acme.test", status: UserStatus.ACTIVE }],
			}),
			getUser: () => ({
				user: { id: "guest", name: "Gus Guest", email: "guest@acme.test", status: UserStatus.ACTIVE },
			}),
		})
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(SystemRoleService, {
			listSystemRoles: () => ({
				holders: [{ userId: "member", email: "member@acme.test", grantedRole: SystemRole.READ }],
			}),
		});
}

async function setup(api: FakeApi, route = "/system/users") {
	await page.viewport(1280, 900);
	return await renderConsole(
		<Routes>
			<Route path="system/users" element={<SystemUsers />} />
			<Route path="system/operators" element={<SystemOperators />} />
			<Route path="dashboard" element={<h1>Dashboard</h1>} />
		</Routes>,
		{ api, route },
	);
}

test("failed directory lookup reports the failure without claiming there is no account", async () => {
	const api = peopleApi().on(UserService, {
		getUser: () => {
			throw new ConnectError("directory unavailable", Code.FailedPrecondition);
		},
	});
	await setup(api, "/system/operators");
	await page.getByRole("button", { name: "Grant role", exact: true }).click();
	const dialog = page.getByRole("dialog", { name: "Grant role", exact: true });
	await dialog.getByRole("textbox", { name: "Email", exact: true }).fill("guest@acme.test");
	await expect.element(dialog).toMatchTextContent("Directory unavailable");
	await expect.element(dialog).not.toMatchTextContent("No user has this email");
	await expect.element(dialog.getByRole("button", { name: "Grant read role" })).toBeDisabled();
	expect(api.requests(UserService, "getUser").at(-1)?.key).toEqual({ case: "email", value: "guest@acme.test" });
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(api.requests(SystemRoleService, "grantSystemRole")).toHaveLength(0);
});

test("canceling a role change leaves the reader grant and sends no mutation", async () => {
	const api = peopleApi();
	await setup(api, "/system/operators");
	const member = page
		.getByRole("table", { name: "Operators", exact: true })
		.getByRole("row")
		.filter({ hasText: "member@acme.test" });
	await page.getByRole("button", { name: "Actions for member@acme.test", exact: true }).click();
	await page.getByRole("menuitem", { name: "Make admin", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
	await expect.element(member).toMatchTextContent("Read");
	expect(api.requests(SystemRoleService, "grantSystemRole")).toHaveLength(0);
});

test("canceling suspension preserves the active account and closing its drawer clears the URL", async () => {
	const api = peopleApi();
	const { router } = await setup(api);
	await page.getByRole("row", { name: "Open Gus Guest", exact: true }).click();
	const drawer = page.getByRole("dialog", { name: "Gus Guest", exact: true });
	await drawer.getByRole("button", { name: "Suspend", exact: true }).click();
	const confirm = page.getByRole("alertdialog");
	await expect.element(confirm).toMatchTextContent("can no longer sign in");
	await confirm.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(confirm).not.toBeInTheDocument();
	await expect.element(drawer.getByText("Active", { exact: true })).toBeVisible();
	await expect.element(drawer.getByRole("button", { name: "Suspend", exact: true })).toBeVisible();
	expect(api.requests(UserService, "setUserStatus")).toHaveLength(0);
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("user")).toBe(false);
});

test("a failed user search leaves its controls usable and clearing it recovers", async () => {
	const api = peopleApi().on(UserService, {
		listUsers: (request) => {
			if (request.query === "failure") throw new ConnectError("User search unavailable", Code.Unavailable);
			return { users: [{ id: "member", name: "Max Member" }] };
		},
	});
	await setup(api);
	const member = page.getByRole("row", { name: "Open Max Member", exact: true });
	await expect.element(member).toBeVisible();
	const search = page.getByRole("textbox", { name: "Search users", exact: true });
	await search.fill("failure");
	await expect.element(page.getByText("User search unavailable.", { exact: true })).toBeVisible();
	await expect.element(member).not.toBeInTheDocument();
	await expect.element(search).toBeVisible();
	await expect.element(search).toBeEnabled();
	await page.getByRole("button", { name: "Clear search", exact: true }).click();
	await expect.element(member).toBeVisible();
	await expect.element(search).toHaveValue("");
	expect(api.requests(UserService, "listUsers").some((request) => request.query === "failure")).toBe(true);
});

test("user page tokens change the URL and rows and disable the last page's Next button", async () => {
	const api = peopleApi().on(UserService, {
		listUsers: (request) => {
			if (request.pageToken === "page-2") return { users: [{ id: "second", name: "Second Page" }] };
			return { users: [{ id: "first", name: "First Page" }], nextPageToken: "page-2" };
		},
	});
	const { router } = await setup(api);
	await expect.element(page.getByRole("row", { name: "Open First Page", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Previous page", exact: true })).toBeDisabled();
	await page.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(page.getByRole("row", { name: "Open Second Page", exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("pages")).toBe("page-2");
	expect(api.requests(UserService, "listUsers").at(-1)?.pageToken).toBe("page-2");
	await expect.element(page.getByRole("button", { name: "Next page", exact: true })).toBeDisabled();
	await page.getByRole("button", { name: "Previous page", exact: true }).click();
	await expect.element(page.getByRole("row", { name: "Open First Page", exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).has("pages")).toBe(false);
});

test("system hides the command palette control and shortcut, and ordinary navigation restores both", async () => {
	const { router } = await setup(peopleApi());
	await expect.element(page.getByRole("heading", { name: "Users", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Search and run commands" })).not.toBeInTheDocument();
	await userEvent.keyboard("{ControlOrMeta>}k{/ControlOrMeta}");
	await expect.element(page.getByRole("dialog", { name: "Command palette" })).not.toBeInTheDocument();
	await router.navigate("/dashboard");
	await expect.element(page.getByRole("button", { name: "Search and run commands" })).toBeVisible();
	await userEvent.keyboard("{ControlOrMeta>}k{/ControlOrMeta}");
	await expect.element(page.getByRole("dialog", { name: "Command palette" })).toBeVisible();
	await userEvent.keyboard("{Escape}");
});
