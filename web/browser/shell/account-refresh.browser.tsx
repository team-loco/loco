import { Code, ConnectError } from "@connectrpc/connect";
import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";

import { FakeApi, renderConsole } from "../fixture";

function accountApi() {
	return new FakeApi()
		.on(OrgService, { listUserOrgs: () => ({ orgs: [] }) })
		.on(TokenService, { getScopes: () => ({ scopes: [] }) })
		.on(ConfigService, { getConfig: () => ({}) });
}

test("a failed background account read keeps the shell mounted and recovers on the next read", async () => {
	await page.viewport(1280, 800);
	let failed = false;
	const api = accountApi().on(UserService, {
		whoAmI: () => {
			if (failed) throw new ConnectError("down", Code.Unavailable);
			return { user: { id: "owner", name: "Olivia Owner" } };
		},
	});
	const { queryClient } = await renderConsole(<h1>Dashboard</h1>, {
		api,
		route: "/dashboard",
	});
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
	const shell = document.querySelector('[data-slot="sidebar-content"]');
	expect(shell).not.toBeNull();
	const removed: Node[] = [];
	const observer = new MutationObserver((records) => {
		for (const record of records) removed.push(...record.removedNodes);
	});
	observer.observe(document.body, { childList: true, subtree: true });
	onTestFinished(() => {
		observer.disconnect();
	});
	failed = true;
	await queryClient.refetchQueries();
	await new Promise<void>((resolve) => {
		requestAnimationFrame(() => {
			requestAnimationFrame(() => {
				resolve();
			});
		});
	});
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
	failed = false;
	await queryClient.refetchQueries();
	expect(api.requests(UserService, "whoAmI")).toHaveLength(3);
	expect(removed.some((node) => node === shell || node.contains(shell))).toBe(false);
	expect(document.querySelector('[data-slot="sidebar-content"]')).toBe(shell);
});

test("a failed initial account read exposes the account error", async () => {
	const api = accountApi().on(UserService, {
		whoAmI: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
	});
	await renderConsole(<h1>Dashboard</h1>, { api, route: "/dashboard" });
	await expect.element(page.getByText("Error loading data", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).not.toBeInTheDocument();
});
