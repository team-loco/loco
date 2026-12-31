import { create } from "@bufbuild/protobuf";
import { onlineManager } from "@tanstack/react-query";
import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";

import { OrgPersonSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { AuthProvider } from "@/auth/AuthProvider";
import { ProtectedLayout } from "@/components/layout/ProtectedLayout";
import { AppLoaderProvider } from "@/context/AppLoader";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { renderApp } from "../fixture";
import { OFFLINE_NOTICE_DELAY_MS } from "@/components/shell/OfflineNotice";
import { base, renderShell, shellApi } from "./controls-fixture";

const member = create(OrgPersonSchema, {
	person: {
		case: "member",
		value: {
			user: { id: "user-1", name: "Olivia Owner" },
			scopes: ["read", "write", "admin"],
		},
	},
});
const other = create(OrgPersonSchema, {
	person: { case: "member", value: { user: { id: "user-2", name: "Max Member" }, scopes: ["read"] } },
});
const api = () =>
	shellApi()
		.on(OrgService, {
			listOrgPeople: () => ({ people: [member, other], memberCount: 2, totalCount: 2 }),
			removeOrgMember: () => ({}),
		})
		.on(WebhookService, { listWebhooks: () => ({ webhooks: [{ id: "hook-1", url: "https://hooks.invalid/loco" }] }) });

const notice = () => page.getByRole("status").filter({ hasText: "You’re offline" });

function goOffline() {
	onlineManager.setOnline(false);
	onTestFinished(() => {
		onlineManager.setOnline(true);
	});
}

/** Loads Resources, goes offline, then opens `to`, a page whose data is not cached. */
async function openWhileOffline(to: string) {
	const shell = await renderShell(`${base}/resources?env=production`, api());
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	goOffline();
	await expect.element(notice()).toBeVisible();
	await shell.router.navigate(to);
}

const reconnect = async () => {
	onlineManager.setOnline(true);
	await expect.element(notice()).not.toBeInTheDocument();
};

test("Team tells the person they are offline, shows no count, and loads on reconnect", async () => {
	await openWhileOffline("/org/org-1/team");
	await expect.element(page.getByRole("heading", { name: "Team", exact: true })).toBeVisible();
	await expect.element(page.getByText("Olivia Owner")).not.toBeInTheDocument();
	const pager = page.getByRole("group", { name: "Rows per page" });
	await expect.element(pager).toBeVisible();
	expect(pager.element().closest("[data-slot=pager]")?.firstElementChild?.textContent).toBe("");
	await reconnect();
	await expect.element(page.getByText("Olivia Owner")).toBeVisible();
});

test("Webhooks tells the person they are offline and loads on reconnect", async () => {
	await openWhileOffline(`${base}/webhooks`);
	await expect.element(page.getByText("hooks.invalid")).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByText("hooks.invalid")).toBeVisible();
});

test("Settings tells the person they are offline and loads on reconnect", async () => {
	await openWhileOffline("/org/org-1/settings?scope=org");
	await expect.element(page.getByRole("heading", { name: "Limits" })).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByRole("heading", { name: "Limits" })).toBeVisible();
});

test("Resources tells the person they are offline and loads on reconnect", async () => {
	const shell = await renderShell("/org/org-1/team", api());
	await expect.element(page.getByText("Olivia Owner")).toBeVisible();
	goOffline();
	await shell.router.navigate(`${base}/resources?env=production`);
	await expect.element(notice()).toBeVisible();
	await expect.element(page.getByText("controls-pilot")).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByText("controls-pilot")).toBeVisible();
});

test("the loader says so while the account is loading", async () => {
	const fake = shellApi();
	const user = fake.hold<{ user: { id: string; name: string } }>();
	fake.on(UserService, { whoAmI: async () => await user.response });
	await renderApp(
		<AppLoaderProvider>
			<AuthProvider>
				<ThemeProvider>
					<ProtectedLayout>
						<h1>Account</h1>
					</ProtectedLayout>
				</ThemeProvider>
			</AuthProvider>
		</AppLoaderProvider>,
		{ api: fake, route: "/org/org-1/team", path: "/org/:orgId/team" },
	);
	goOffline();
	await expect.element(page.getByText("You’re offline", { exact: true })).toBeVisible();
	user.release({ user: { id: "user-1", name: "Olivia Owner" } });
	await reconnect();
});

test("a brief loss of connection shows no notice", async () => {
	await renderShell("/org/org-1/team", api());
	await expect.element(page.getByText("Olivia Owner")).toBeVisible();
	onlineManager.setOnline(false);
	await new Promise((resolve) => setTimeout(resolve, OFFLINE_NOTICE_DELAY_MS / 2));
	onlineManager.setOnline(true);
	await new Promise((resolve) => setTimeout(resolve, OFFLINE_NOTICE_DELAY_MS));
	await expect.element(notice()).not.toBeInTheDocument();
});

test("removing a member while offline fails at once and sends nothing more on reconnect", async () => {
	const shell = await renderShell("/org/org-1/team", api().unreachable(OrgService, "removeOrgMember"));
	await page.getByRole("button", { name: "Actions for Max Member" }).click();
	await page.getByRole("menuitem", { name: /^Remove from acme/ }).click();
	goOffline();
	await page.getByRole("button", { name: "Remove", exact: true }).click();
	await expect.element(page.getByText("Failed to fetch.", { exact: true })).toBeVisible();
	expect(shell.api.requests(OrgService, "removeOrgMember")).toHaveLength(1);
	onlineManager.setOnline(true);
	await new Promise((resolve) => setTimeout(resolve, 500));
	expect(shell.api.requests(OrgService, "removeOrgMember")).toHaveLength(1);
});
