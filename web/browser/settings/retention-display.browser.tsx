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

async function renderLimits(buildImagesPerResource = 0, seconds = 7776000n) {
	const api = new FakeApi()
		.on(ConfigService, {
			getConfig: () => ({ historyRetention: { buildImagesPerResource, events: { seconds } } }),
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
}

function retentionValue(label: string) {
	return page
		.getByRole("region", { name: "Limits", exact: true })
		.getByRole("row")
		.filter({ has: page.getByRole("cell", { name: label, exact: true }) })
		.getByRole("cell")
		.nth(3);
}

for (const narrow of [false, true]) {
	test(`install retention is readable with cleanup disabled (${narrow ? "phone" : "desktop"})`, async () => {
		await page.viewport(narrow ? 390 : 1280, narrow ? 844 : 900);
		await renderLimits();
		await expect.element(retentionValue("Build images")).toMatchTextContent(/^Cleanup disabled$/);
		await expect.element(retentionValue("Events and webhook deliveries")).toMatchTextContent(/^90 days$/);
		await expect.element(retentionValue("Expired API tokens")).toMatchTextContent(/^30 days$/);
		await expect
			.element(page.getByRole("region", { name: "Limits", exact: true }).getByText("Raised", { exact: true }))
			.not.toBeInTheDocument();
		if (narrow) {
			const value = retentionValue("Events and webhook deliveries").element();
			value.scrollIntoView();
			const table = value.closest('[data-slot="data-table"]');
			expect(table?.scrollLeft).toBeGreaterThan(0);
			expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
			await expect.element(value).toBeInViewport();
		}
	});
}

test("custom image counts and fractional retention days display without an override marker", async () => {
	await renderLimits(7, 129600n);
	await expect.element(retentionValue("Build images")).toMatchTextContent(/^7$/);
	await expect.element(retentionValue("Events and webhook deliveries")).toMatchTextContent(/^1\.5 days$/);
	await expect
		.element(page.getByRole("region", { name: "Limits", exact: true }).getByText("Raised", { exact: true }))
		.not.toBeInTheDocument();
});
