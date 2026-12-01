import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { TokenService, EntityType } from "@gen/loco/token/v1/token_pb";
import { UserService, UserSchema, SessionKind } from "@gen/loco/user/v1/user_pb";
import { DeleteAccount } from "@/pages/settings/DeleteAccount";
import { PersonalSettings } from "@/pages/Settings";
import { FakeApi, renderConsole } from "../fixture";

const user = create(UserSchema, { id: "owner", name: "Olivia Owner", email: "owner@acme.test" });
function accountApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user }),
			listSessions: () => ({ sessions: [] }),
			getAccountDeletionImpact: () => ({}),
		})
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(TokenService, { getScopes: () => ({ scopes: [] }) })
		.on(ConfigService, { getConfig: () => ({}) });
}
async function setup(ui = <DeleteAccount user={user} />, api = accountApi()) {
	return await renderConsole(ui, { api, route: "/profile" });
}
const deleteButton = () => page.getByRole("button", { name: "Delete account", exact: true });

test("deletion stays disabled when the impact check fails and Retry restores it", async () => {
	let failed = true;
	const api = accountApi().on(UserService, {
		getAccountDeletionImpact: () => {
			if (failed) throw new ConnectError("Account check unavailable", Code.Unavailable);
			return {};
		},
	});
	await setup(undefined, api);
	await expect.element(page.getByText("Account check unavailable.", { exact: true })).toBeVisible();
	await expect.element(deleteButton()).toBeDisabled();
	failed = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(deleteButton()).toBeEnabled();
	expect(api.requests(UserService, "getAccountDeletionImpact")).toHaveLength(2);
});

test("token paging retains rows and focus while pending, sends one cursor and restores the previous page", async () => {
	const api = accountApi();
	const next = api.hold<{ ownedTokens: { name: string }[] }>();
	api.on(UserService, {
		getAccountDeletionImpact: async (request) => {
			if (request.pageToken) return await next.response;
			return {
				ownedTokens: Array.from({ length: 10 }, (_, i) => ({
					name: `automation-${i}`,
					entityType: EntityType.WORKSPACE,
					entityId: "ws-1",
				})),
				nextPageToken: "second",
			};
		},
	});
	await setup(undefined, api);
	const tokens = page.getByRole("list", { name: "Surviving automation tokens", exact: true });
	await expect.element(tokens.getByRole("listitem")).toHaveLength(10);
	const nextPage = page.getByRole("button", { name: "Next page", exact: true });
	await nextPage.click();
	await expect.poll(() => api.requests(UserService, "getAccountDeletionImpact")).toHaveLength(2);
	await expect.element(tokens.getByRole("listitem")).toHaveLength(10);
	await expect.element(nextPage).toHaveFocus();
	await nextPage.click();
	expect(api.requests(UserService, "getAccountDeletionImpact")).toHaveLength(2);
	next.release({ ownedTokens: [{ name: "automation-11" }, { name: "automation-12" }] });
	await expect.element(tokens.getByRole("listitem")).toHaveLength(2);
	await page.getByRole("button", { name: "Previous page", exact: true }).click();
	await expect.element(tokens.getByRole("listitem")).toHaveLength(10);
	expect(api.requests(UserService, "getAccountDeletionImpact")[1]).toMatchObject({ pageToken: "second", pageSize: 10 });
});

test("canceling token revocation restores focus and sends no revocation", async () => {
	const api = accountApi().on(UserService, {
		getAccountDeletionImpact: () => ({
			ownedTokens: [{ name: "automation-10", canRevoke: true, entityType: EntityType.WORKSPACE, entityId: "ws-1" }],
		}),
	});
	await setup(undefined, api);
	const revoke = page.getByRole("button", { name: "Revoke", exact: true });
	await revoke.click();
	const dialog = page.getByRole("alertdialog", { name: "Revoke automation-10?", exact: true });
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(revoke).toHaveFocus();
	expect(api.requests(TokenService, "revokeToken")).toHaveLength(0);
});

test("email confirmation gates deletion, cancellation restores focus, and administrator blockers link to Team", async () => {
	let blocked = false;
	const api = accountApi().on(UserService, {
		getAccountDeletionImpact: () => ({
			lastActiveAdminOrganizations: blocked ? [{ orgId: "org-acme", orgName: "acme" }] : [],
		}),
	});
	await setup(undefined, api);
	await deleteButton().click();
	const dialog = page.getByRole("alertdialog", { name: "Delete your account", exact: true });
	const confirm = dialog.getByRole("button", { name: "Delete account", exact: true });
	await expect.element(dialog).toMatchTextContent("tokens you issued keep working");
	await expect.element(confirm).toBeDisabled();
	await dialog.getByRole("textbox").fill("someone@acme.test");
	await expect.element(confirm).toBeDisabled();
	await dialog.getByRole("textbox").fill(user.email);
	await expect.element(confirm).toBeEnabled();
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(deleteButton()).toHaveFocus();
	blocked = true;
	await page.getByRole("button", { name: "Check again", exact: true }).click();
	await expect.poll(() => api.requests(UserService, "getAccountDeletionImpact")).toHaveLength(2);
	await deleteButton().click();
	await expect
		.element(dialog.getByText("These organizations need another active administrator", { exact: true }))
		.toBeVisible();
	await expect
		.element(dialog.getByRole("link").filter({ hasText: /^acme$/ }))
		.toHaveAttribute("href", "/org/org-acme/team");
	await dialog.getByRole("textbox").fill(user.email);
	await expect.element(confirm).toBeDisabled();
	expect(api.requests(UserService, "deleteUser")).toHaveLength(0);
});

test("a nameless profile displays its email without a dirty edit until the name changes", async () => {
	const api = accountApi().on(UserService, { whoAmI: () => ({ user: { ...user, name: "" } }) });
	await setup(<PersonalSettings />, api);
	const name = page.getByRole("textbox", { name: "Name", exact: true });
	await expect.element(name).toHaveValue(user.email);
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).not.toBeInTheDocument();
	await name.fill("Oscar");
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).toBeEnabled();
});

test("active sessions retry reads, label devices and allow retrying a failed inline sign-out", async () => {
	const now = Date.now();
	let failed = true;
	let revokeFailed = true;
	const api = accountApi().on(UserService, {
		listSessions: () => {
			if (failed) throw new ConnectError("Session list unavailable", Code.Unavailable);
			return {
				sessions: [
					{
						id: "cli-session",
						kind: SessionKind.CLI,
						userAgent: "loco/v1.2.3 (darwin arm64; build-box)",
						ipAddress: "203.0.113.9",
						lastUsedAt: timestampFromMs(now - 3_600_000),
						createdAt: timestampFromMs(now - 86_400_000),
					},
					{
						id: "browser-session",
						current: true,
						kind: SessionKind.WEB,
						userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X) Chrome/135.0.0.0",
						lastUsedAt: timestampFromMs(now),
					},
				],
			};
		},
		revokeSession: () => {
			if (revokeFailed) throw new ConnectError("Try signing out again", Code.Unavailable);
			return {};
		},
	});
	await setup(<PersonalSettings />, api);
	await expect.element(page.getByText("Session list unavailable.", { exact: true })).toBeVisible();
	failed = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	const sessions = page.getByRole("list", { name: "Active sessions", exact: true });
	await expect.element(sessions.getByRole("listitem")).toHaveLength(2);
	const heading = page.getByRole("heading", { name: "Active sessions", exact: true });
	expect(heading.element().nextElementSibling?.textContent).toBe("2");
	const current = sessions.getByRole("listitem").first();
	await expect.element(current.getByText("Chrome on macOS", { exact: true })).toBeVisible();
	await expect.element(current.getByText("This browser", { exact: true })).toBeVisible();
	await expect.element(current.getByText("Active now", { exact: true })).toBeVisible();
	const cli = sessions.getByRole("listitem").filter({ hasText: "Loco CLI on build-box" });
	await expect.element(cli).toMatchTextContent("macOS arm64, v1.2.3, 203.0.113.9");
	await expect.element(cli.getByText("Active 1h ago", { exact: true })).toBeVisible();
	await expect.element(cli).toMatchTextContent("Signed in ");
	const signOut = cli.getByRole("button", { name: "Sign out Loco CLI on build-box session" });
	await signOut.click();
	const confirmation = cli.getByRole("group", { name: "Confirm sign out" });
	await expect.element(confirmation).toMatchTextContent("Sign out this session?");
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
	await confirmation.getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.element(signOut).toBeVisible();
	expect(api.requests(UserService, "revokeSession")).toHaveLength(0);
	await signOut.click();
	await confirmation.getByRole("button", { name: "Sign out", exact: true }).click();
	await expect.element(confirmation.getByRole("alert")).toHaveTextContent("Try signing out again.");
	revokeFailed = false;
	await confirmation.getByRole("button", { name: "Sign out", exact: true }).click();
	await expect.element(cli).not.toBeInTheDocument();
	expect(api.requests(UserService, "revokeSession")).toMatchObject([
		{ sessionId: "cli-session" },
		{ sessionId: "cli-session" },
	]);
	await expect.element(page.getByText("Signed out Loco CLI on build-box", { exact: true })).toBeVisible();
});

test("disabling toasts keeps copying and local feedback while enabling them restores copy notifications", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await setup(<PersonalSettings />);
	const toasts = page.getByRole("switch", { name: "Toasts", exact: true });
	const copyId = page.getByTitle("Copy ID", { exact: true });
	await toasts.click();
	await expect.element(toasts).not.toBeChecked();
	await copyId.click();
	expect(copy).toHaveBeenLastCalledWith(user.id);
	await expect.element(page.getByTitle("Copied", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Copied ID", { exact: true })).not.toBeInTheDocument();
	await toasts.click();
	await expect.element(page.getByText("Toasts are on", { exact: true })).toBeVisible();
	await copyId.click();
	await expect.element(page.getByText("Copied ID", { exact: true })).toBeVisible();
});
