import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { OrganizationSchema, OrgLimitsSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { Settings } from "@/pages/Settings";
import { AuthProvider } from "@/auth/AuthProvider";
import { ContextProvider } from "@/context/ContextProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { TokenService, EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { FakeApi, renderApp } from "../fixture";

for (const narrow of [false, true]) {
	test(`install retention is readable with cleanup disabled (${narrow ? "phone" : "desktop"})`, async () => {
		await page.viewport(narrow ? 390 : 1280, narrow ? 844 : 900);
		const api: FakeApi = new FakeApi()
			.on(ConfigService, {
				getConfig: () => ({ historyRetention: { buildImagesPerResource: 0, events: { seconds: 7776000n } } }),
			})
			.on(OrgService, {
				getOrg: () => ({ organization: create(OrganizationSchema, { id: "org-1", name: "Acme" }) }),
				getOrgLimits: () => ({ limits: create(OrgLimitsSchema, { limits: { expiredTokenRetentionDays: 30 } }) }),
				listOrgPeople: () => ({}),
				listOrgMembers: () => ({}),
			})
			.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
			.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
			.on(WorkspaceService, { listOrgWorkspaces: () => ({ workspaces: [] }) });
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
		const images = page.getByRole("row").filter({ has: page.getByRole("cell", { name: "Build images", exact: true }) });
		const events = page
			.getByRole("row")
			.filter({ has: page.getByRole("cell", { name: "Events and webhook deliveries", exact: true }) });
		const tokens = page
			.getByRole("row")
			.filter({ has: page.getByRole("cell", { name: "Expired API tokens", exact: true }) });
		await expect.element(images.getByRole("cell").last()).toMatchTextContent(/^Cleanup disabled$/);
		await expect.element(events.getByRole("cell").last()).toMatchTextContent(/^90 days$/);
		await expect.element(tokens.getByRole("cell").last()).toMatchTextContent(/^30 days$/);
		await expect.element(images.getByText("Raised", { exact: true })).not.toBeInTheDocument();
		if (narrow) {
			const value = events.getByRole("cell").last().element();
			value.scrollIntoView();
			const table = value.closest('[data-slot="data-table"]');
			expect(table?.scrollLeft).toBeGreaterThan(0);
			expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
			await expect.element(events.getByRole("cell").last()).toBeInViewport();
		}
	});
}

test("custom image counts and fractional retention days display without an override marker", async () => {
	const api: FakeApi = new FakeApi()
		.on(ConfigService, {
			getConfig: () => ({ historyRetention: { buildImagesPerResource: 7, events: { seconds: 129600n } } }),
		})
		.on(OrgService, {
			getOrg: () => ({ organization: create(OrganizationSchema, { id: "org-1", name: "Acme" }) }),
			getOrgLimits: () => ({ limits: create(OrgLimitsSchema, { limits: { expiredTokenRetentionDays: 30 } }) }),
			listOrgPeople: () => ({}),
			listOrgMembers: () => ({}),
		})
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(WorkspaceService, { listOrgWorkspaces: () => ({ workspaces: [] }) });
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
	await expect
		.element(
			page
				.getByRole("row")
				.filter({ has: page.getByRole("cell", { name: "Build images", exact: true }) })
				.getByRole("cell")
				.last(),
		)
		.toMatchTextContent(/^7$/);
	await expect
		.element(
			page
				.getByRole("row")
				.filter({ has: page.getByRole("cell", { name: "Events and webhook deliveries", exact: true }) })
				.getByRole("cell")
				.last(),
		)
		.toMatchTextContent(/^1\.5 days$/);
	await expect
		.element(page.getByRole("region", { name: "Limits", exact: true }).getByText("Raised", { exact: true }))
		.not.toBeInTheDocument();
});
