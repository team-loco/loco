import { ColorMode } from "@gen/loco/user/v1/preferences_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Resource } from "@/pages/Resource";
import { Secrets } from "@/pages/Secrets";

import { Link, Route, Routes, useParams } from "react-router";
import { useResourceData } from "@/pages/resource/model";
import { AuthProvider } from "@/auth/AuthProvider";
import { ProtectedRoute } from "@/components/ProtectedRoute";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { FakeApi, renderApp } from "../fixture";

const base = "/org/org-1/wks/ws-1";
const palette = () => page.getByRole("dialog", { name: "Command palette" });
const query = () =>
	palette().getByRole("combobox", {
		name: "Search resources, pages and actions",
	});
const search = () => page.getByRole("button", { name: "Search and run commands" });

function shellApi() {
	return new FakeApi()
		.on(UserService, {
			whoAmI: () => ({ user: { id: "owner", name: "Olivia Owner" } }),
		})
		.on(TokenService, {
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
					entityType: EntityType.ORGANIZATION,
					entityId: "org-1",
					scope,
				})),
			}),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: { id: "ws-1", orgId: "org-1", name: "shared" },
			}),
			listOrgWorkspaces: () => ({
				workspaces: [
					{ id: "ws-1", orgId: "org-1", name: "shared" },
					{ id: "ws-2", orgId: "org-1", name: "sibling" },
				],
			}),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({ serviceDefaults: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } }),
		})
		.on(ResourceService, { listWorkspaceResources: () => ({ resources: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) });
}

async function setup(
	ui = <h1>Resources</h1>,
	api = shellApi(),
	suffix = "resources",
	path = "/org/:orgId/wks/:workspaceId/*",
) {
	await page.viewport(1280, 800);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Routes>
					<Route element={<ProtectedRoute />}>
						<Route path={path} element={ui} />
						<Route path="/tokens" element={<h1>Tokens</h1>} />
					</Route>
				</Routes>
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: `${base}/${suffix}` },
	);
}

test("the command trigger works with a closed sidebar and on a phone, restores focus and resets selection", async () => {
	const { router } = await setup();
	await expect.element(search()).toBeVisible();
	await expect.element(search().getByText("Search or jump to…")).toBeVisible();
	const sidebar = page.elementLocator(document.querySelector('[data-sidebar="sidebar"]')!);
	await expect.element(sidebar.getByRole("button", { name: "Search and run commands" })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Close sidebar" }).click();
	await expect.element(search().getByText("Search or jump to…")).toBeVisible();
	await page
		.elementLocator(document.querySelector('[data-slot="top-bar"]')!)
		.getByRole("button", { name: "Open sidebar" })
		.click();
	await expect.element(search().getByText("Search or jump to…")).toBeVisible();
	await page.viewport(390, 844);
	await expect.element(search()).toBeVisible();
	await expect.element(search().getByText("Search or jump to…")).not.toBeVisible();
	await page
		.elementLocator(document.querySelector('[data-slot="top-bar"]')!)
		.getByRole("button", { name: "Open sidebar" })
		.click();
	await expect.element(page.getByRole("dialog")).toBeVisible();
	await expect.element(page.getByRole("separator", { name: "Resize sidebar" })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
	await search().click();
	await expect.element(query()).toHaveFocus();
	await userEvent.keyboard("{Escape}");
	await expect.element(palette()).not.toBeInTheDocument();
	await page.viewport(1280, 800);
	await search().click();
	await userEvent.keyboard("{Escape}");
	await expect.element(search()).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await expect.element(query()).toHaveFocus();
	const results = palette().getByRole("listbox", { name: "Results" });
	for (const name of ["Actions", "Copy", "Go to"])
		await expect.element(results.getByRole("group", { name, exact: true })).toBeVisible();
	await expect.element(results.getByRole("group", { name: "Workspaces" })).not.toBeInTheDocument();
	for (const name of ["New resource", "New token", "New webhook"]) {
		await expect.element(palette().getByRole("option", { name, exact: true })).toHaveAttribute("aria-selected", "true");
		await userEvent.keyboard("{ArrowDown}");
	}
	await userEvent.keyboard("{Home}{Escape}");
	await search().click();
	await expect
		.element(palette().getByRole("option", { name: "New resource", exact: true }))
		.toHaveAttribute("aria-selected", "true");
	await query().fill("sibling");
	await expect
		.element(results.getByRole("group", { name: "Workspaces" }).getByRole("option", { name: /^Switch to sibling/ }))
		.toBeVisible();
	await query().fill("api keys");
	await expect
		.element(palette().getByRole("option", { name: "Tokens", exact: true }))
		.toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{Enter}");
	await expect.element(palette()).not.toBeInTheDocument();
	expect(router.state.location.pathname).toBe("/tokens");
	await expect.element(search()).toHaveFocus();
	const resources = page.getByRole("link", { name: "Resources", exact: true });
	await resources.click();
	await userEvent.keyboard("{ControlOrMeta>}k{/ControlOrMeta}");
	await expect.element(query()).toHaveFocus();
	await userEvent.keyboard("{Escape}");
	await expect.element(resources).toHaveFocus();
});

test("mode radios and nested commands support keyboard navigation and preserve typed searches", async () => {
	const api = shellApi();
	api.preferences.account.colorMode = ColorMode.LIGHT;
	await setup(undefined, api);
	await page.getByRole("button").filter({ hasText: "Olivia Owner" }).click();
	const mode = page.getByRole("radiogroup", { name: "Mode", exact: true });
	const light = mode.getByRole("radio", { name: "Light", exact: true });
	const dark = mode.getByRole("radio", { name: "Dark", exact: true });
	const system = mode.getByRole("radio", { name: "System", exact: true });
	await expect.element(light).toHaveAttribute("aria-checked", "true");
	expect(document.documentElement.classList.contains("dark")).toBe(false);
	await dark.click();
	await expect.element(dark).toHaveAttribute("aria-checked", "true");
	expect(document.documentElement.classList.contains("dark")).toBe(true);
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(light).toHaveFocus();
	expect(document.documentElement.classList.contains("dark")).toBe(false);
	await expect.element(light).toHaveAttribute("aria-checked", "true");
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(system).toHaveFocus();
	await expect.element(system).toHaveAttribute("aria-checked", "true");
	await expect.poll(() => api.preferences.account.colorMode).toBe(ColorMode.SYSTEM);
	await userEvent.keyboard("{Escape}");
	await search().click();
	await query().fill("Set mode");
	await userEvent.keyboard("{Enter}");
	const chooseMode = palette().getByRole("combobox", { name: "Choose a mode" });
	await expect.element(chooseMode).toHaveFocus();
	await expect.element(palette().getByRole("option", { name: /^System/ })).toHaveAttribute("aria-selected", "true");
	await chooseMode.fill("dark");
	await userEvent.keyboard("{Backspace}");
	await expect.element(chooseMode).toHaveValue("dar");
	await userEvent.keyboard("{Escape}");
	await expect.element(query()).toHaveFocus();
	await expect.element(query()).toHaveValue("");
	await query().fill("Set theme");
	await userEvent.keyboard("{Enter}");
	await expect.element(palette().getByRole("combobox", { name: "Choose a theme" })).toHaveFocus();
	await userEvent.keyboard("{Backspace}");
	await expect.element(query()).toHaveFocus();
	await query().fill("Set theme");
	await userEvent.keyboard("{Enter}");
	await palette().getByRole("button", { name: "Back to all commands", exact: true }).click();
	await expect.element(query()).toHaveFocus();
	await query().fill("Set mode");
	await userEvent.keyboard("{Enter}");
	await chooseMode.fill("dark");
	await userEvent.keyboard("{Enter}");
	await expect.element(palette()).not.toBeInTheDocument();
	await expect.poll(() => api.preferences.account.colorMode).toBe(ColorMode.DARK);
	expect(document.documentElement.classList.contains("dark")).toBe(true);
});

test("shortcut help opens from commands, the account menu and ?, and leaves typing alone", async () => {
	await setup();
	const shortcuts = page.getByRole("dialog", {
		name: "Keyboard shortcuts",
		exact: true,
	});
	await search().click();
	await query().fill("Keyboard shortcuts");
	await userEvent.keyboard("{Enter}");
	await expect.element(shortcuts).toBeVisible();
	await expect.element(shortcuts).toMatchTextContent("Search and commands");
	await userEvent.keyboard("{Escape}");
	await expect.element(shortcuts).not.toBeInTheDocument();
	await page.getByRole("button").filter({ hasText: "Olivia Owner" }).click();
	const shortcutsAction = page.getByRole("menuitem", { name: "Keyboard shortcuts", exact: true });
	await expect.element(shortcutsAction.getByText("?", { exact: true })).toBeVisible();
	await shortcutsAction.click();
	await expect.element(shortcuts).toBeVisible();
	await shortcuts.getByRole("button", { name: "Close", exact: true }).click();
	await page.getByRole("heading", { name: "Resources", exact: true }).click();
	await userEvent.keyboard("?");
	await expect.element(shortcuts).toBeVisible();
	await expect.element(shortcuts).toMatchTextContent("Previous or next item, with its panel open");
	await userEvent.keyboard("?");
	await expect.element(shortcuts).not.toBeInTheDocument();
	await search().click();
	await userEvent.keyboard("?");
	await expect.element(query()).toHaveValue("?");
	await expect.element(palette()).toBeVisible();
});

test("the not-found page preserves its path, omits shell navigation and restores palette focus", async () => {
	const api = shellApi().on(ResourceService, {
		getResource: () => {
			throw new ConnectError("missing", Code.NotFound);
		},
	});
	await setup(<Resource />, api, "resource/missing?x=1", "/org/:orgId/wks/:workspaceId/resource/:resourceId");
	await expect.element(page.getByRole("heading", { name: "Page not found", exact: true })).toBeVisible();
	await expect.element(page.getByText(`${base}/resource/missing?x=1`, { exact: true })).toBeVisible();
	await expect.element(page.getByRole("link", { name: "Loco dashboard" })).toBeVisible();
	const dashboard = page.getByRole("link", {
		name: "Go to dashboard",
		exact: true,
	});
	for (const name of ["Resources", "Logs"])
		await expect.element(page.getByRole("link", { name, exact: true })).not.toBeInTheDocument();
	await expect.element(search()).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: /^Command palette/ })).not.toBeInTheDocument();
	dashboard.element().focus();
	await userEvent.keyboard("{ControlOrMeta>}k{/ControlOrMeta}");
	await expect.element(query()).toHaveFocus();
	await userEvent.keyboard("{Escape}");
	await expect.element(dashboard).toHaveFocus();
});

test("an own-workspace page loads without waiting for workspace metadata", async () => {
	const api = shellApi();
	const workspace = api.hold<never>();
	api.on(WorkspaceService, { getWorkspace: async () => await workspace.response });
	await setup(<Secrets />, api, "secrets");
	await expect.poll(() => api.requests(SecretService, "listSecrets")).toHaveLength(1);
	expect(api.requests(WorkspaceService, "getWorkspace")).toHaveLength(1);
});

test("a cold page does not expose a loader for scopes that are still pending", async () => {
	const api = shellApi();
	const scopes = api.hold<never>();
	api.on(TokenService, { getScopes: async () => await scopes.response });
	await setup(<Secrets />, api, "secrets");
	await expect.element(search()).toBeVisible();
	expect(api.requests(OrgService, "listUserOrgs")).toHaveLength(1);
	expect(document.querySelectorAll('[data-slot="page-loader"]')).toHaveLength(0);
});

function holdingOnly(...scopes: Scope[]) {
	return shellApi().on(TokenService, {
		getScopes: () => ({
			scopes: [
				{ entityType: EntityType.ORGANIZATION, entityId: "org-1", scope: Scope.MEMBER },
				...scopes.map((scope) => ({ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope })),
			],
		}),
	});
}

test("write held without read does not offer pages that need read", async () => {
	const api = holdingOnly(Scope.WRITE);
	await setup(<h1>Resources</h1>, api);
	await search().click();
	await expect.element(query()).toBeVisible();
	await expect.element(page.getByRole("link", { name: "Secrets", exact: true })).not.toBeInTheDocument();
	expect(api.requests(ResourceService, "listWorkspaceResources")).toHaveLength(0);
});

test("read held offers the pages that need read", async () => {
	const api = holdingOnly(Scope.READ);
	await setup(<h1>Resources</h1>, api);
	await expect.element(page.getByRole("link", { name: "Secrets", exact: true })).toBeVisible();
	await search().click();
	await expect.element(query()).toBeVisible();
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
});

function OpenedResource() {
	const { resourceId = "" } = useParams();
	const { resource, isLoading } = useResourceData(resourceId);
	return isLoading ? <p>Loading resource</p> : <h1>{resource?.name}</h1>;
}

test("a resource page opened after resting on its link shows the prefetched data", async () => {
	// Only the prefetch is answered; the page's own requests stay pending, so it can show data only from the prefetch.
	const later = shellApi().hold<never>();
	let answered = false;
	const once = async <T,>(value: T): Promise<T> => (answered ? await later.response : value);
	const api = shellApi()
		.on(ResourceService, {
			getResource: async () =>
				await once({
					resource: {
						id: "res-1",
						workspaceId: "ws-1",
						name: "web",
						slug: "web",
						environmentStatuses: [
							{
								environmentId: "env-1",
								environmentSlug: "production",
								regions: [{ region: "us-ca-1", deploymentId: "dep-1" }],
							},
						],
					},
				}),
		})
		.on(DeploymentService, {
			listDeployments: async () => await once({ deployments: [] }),
			getDeployment: async ({ deploymentId }) => await once({ deployment: { id: deploymentId } }),
		});
	await setup(
		<Routes>
			<Route path="resource/:resourceId" element={<OpenedResource />} />
			<Route path="*" element={<Link to={`${base}/resource/res-1?env=production`}>web</Link>} />
		</Routes>,
		api,
	);
	await page.getByRole("link", { name: "web", exact: true }).hover();
	await expect.poll(() => api.requests(ResourceService, "getResource").length).toBe(1);
	await expect.poll(() => api.requests(DeploymentService, "getDeployment").length).toBe(1);
	expect(api.requests(DeploymentService, "listDeployments")[0]).toMatchObject({
		resourceId: "res-1",
		environmentId: "env-1",
	});
	answered = true;
	await page.getByRole("link", { name: "web", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "web", exact: true })).toBeVisible();
	expect(document.body.textContent).not.toContain("Loading resource");
});
