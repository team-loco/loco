import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { PreviewSchema, PreviewService } from "@gen/loco/preview/v1/preview_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";
import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { ContextProvider } from "@/context/ContextProvider";
import { Toaster } from "@/components/design/Sonner";
import { TooltipProvider } from "@/components/design/Tooltip";
import { ThemeContext } from "@/lib/theme-context";
import { toast } from "@/lib/toast";
import { Previews } from "@/pages/Previews";
import { FakeApi, renderApp, staticTheme } from "../fixture";

const HOUR_MS = 3_600_000;

function fixture(previews = [pullRequestPreview(), cliPreview()]) {
	const state = { previews, listFails: false };
	const api = new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(WorkspaceService, { getWorkspace: () => ({ workspace: { id: "ws-1", name: "shared", orgId: "org-1" } }) })
		.on(PreviewService, {
			listPreviews: () => {
				if (state.listFails) throw new ConnectError("unavailable", Code.Unavailable);
				return { previews: state.previews };
			},
			extendPreview: (req) => {
				state.previews = state.previews.map((p) =>
					p.environmentId === req.environmentId
						? create(PreviewSchema, { ...p, expiresAt: timestampFromMs(Date.now() + 30 * HOUR_MS) })
						: p,
				);
				return {};
			},
		})
		.on(EnvironmentService, {
			deleteEnvironment: (req) => {
				state.previews = state.previews.filter((p) => p.environmentId !== req.environmentId);
				return {};
			},
		});
	return { api, state };
}

function pullRequestPreview() {
	return create(PreviewSchema, {
		environmentId: "env-pr-7",
		slug: "pr-7",
		baseSlug: "production",
		repository: "acme/web",
		ref: "feature/checkout",
		pullRequest: 7,
		expiresAt: timestampFromMs(Date.now() + 6.5 * HOUR_MS),
	});
}

function cliPreview() {
	return create(PreviewSchema, {
		environmentId: "env-ref",
		slug: "ref-1ea399",
		baseSlug: "staging",
		ref: "feature/3579",
		expiresAt: timestampFromMs(Date.now() + 2 * HOUR_MS),
	});
}

async function setup(f = fixture()) {
	await page.viewport(1280, 900);
	onTestFinished(() => {
		toast.dismiss();
	});
	await renderApp(
		<ContextProvider>
			<ThemeContext value={staticTheme}>
				<TooltipProvider>
					<Previews />
					<Toaster />
				</TooltipProvider>
			</ThemeContext>
		</ContextProvider>,
		{ api: f.api, route: "/org/org-1/wks/ws-1/previews", path: "/org/:orgId/wks/:workspaceId/previews" },
	);
	return f;
}

async function action(slug: string, name: string) {
	await page.getByRole("button", { name: `Actions for ${slug}`, exact: true }).click();
	const menu = page.getByRole("menu", { name: `Actions for ${slug}`, exact: true });
	await menu.getByRole("menuitem", { name, exact: true }).click();
}

test("lists each preview with what it runs, the environment it copies and when it expires", async () => {
	await setup();
	const link = page.getByRole("link", { name: "pr-7", exact: true });
	await expect.element(link).toBeVisible();
	expect(link.element().getAttribute("href")).toBe("/org/org-1/wks/ws-1/resources?env=pr-7");
	await expect.element(page.getByText("acme/web #7", { exact: true })).toBeVisible();
	await expect.element(page.getByText("feature/3579", { exact: true })).toBeVisible();
	await expect.element(page.getByText("production", { exact: true })).toBeVisible();
	await expect.element(page.getByText("in 6h", { exact: true })).toBeVisible();
});

test("extends a preview by a day and shows its new expiry", async () => {
	const f = await setup();
	await action("pr-7", "Extend by 24 hours");
	await expect.element(page.getByText("in 1d", { exact: true })).toBeVisible();
	expect(f.api.requests(PreviewService, "extendPreview")).toMatchObject([{ environmentId: "env-pr-7", hours: 31 }]);
});

test("extending a preview with days left adds a day to its expiry, not to now", async () => {
	const f = await setup(fixture([{ ...pullRequestPreview(), expiresAt: timestampFromMs(Date.now() + 72 * HOUR_MS) }]));
	await action("pr-7", "Extend by 24 hours");
	await expect.poll(() => f.api.requests(PreviewService, "extendPreview")).toHaveLength(1);
	expect(f.api.requests(PreviewService, "extendPreview")[0]).toMatchObject({ hours: 96 });
});

test("deletes a preview's environment after confirming", async () => {
	const f = await setup();
	await action("ref-1ea399", "Delete preview");
	await page.getByRole("button", { name: "Delete preview", exact: true }).click();
	await expect.element(page.getByRole("link", { name: "ref-1ea399", exact: true })).not.toBeInTheDocument();
	expect(f.api.requests(EnvironmentService, "deleteEnvironment")).toMatchObject([{ environmentId: "env-ref" }]);
});

test("a workspace without previews says how to make one", async () => {
	await setup(fixture([]));
	await expect.element(page.getByRole("heading", { name: "No previews", exact: true })).toBeVisible();
	await expect
		.poll(() => page.getByRole("link", { name: "Docs", exact: true }).element().getAttribute("href"))
		.toMatch(/\/deployment\/previews\/$/);
});

function appFixture() {
	const f = fixture();
	const workspace = { id: "ws-1", name: "shared", orgId: "org-1" };
	f.api
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Olivia Owner" } }) })
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			getOrgLimits: () => ({}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace }),
			listOrgWorkspaces: () => ({ workspaces: [workspace], totalCount: 1 }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" },
					...f.state.previews.map((p) => ({ id: p.environmentId, workspaceId: "ws-1", slug: p.slug, name: p.slug })),
				],
			}),
		});
	return f;
}

async function renderRoutes(f: ReturnType<typeof fixture>) {
	await page.viewport(1280, 900);
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api: f.api, route: "/org/org-1/wks/ws-1/previews", path: "*" },
	);
}

test("the workspace route /previews opens the Previews page", async () => {
	await renderRoutes(appFixture());
	await expect.element(page.getByRole("heading", { name: "Previews", exact: true })).toBeVisible();
	await expect.element(page.getByRole("link", { name: "pr-7", exact: true })).toBeVisible();
});

test("deleting or extending a preview reloads the environment list the switcher and settings read", async () => {
	const f = appFixture();
	await renderRoutes(f);
	await expect.element(page.getByRole("link", { name: "ref-1ea399", exact: true })).toBeVisible();
	const before = f.api.requests(EnvironmentService, "listEnvironments").length;
	await action("pr-7", "Extend by 24 hours");
	await expect.poll(() => f.api.requests(EnvironmentService, "listEnvironments").length).toBeGreaterThan(before);
	const afterExtend = f.api.requests(EnvironmentService, "listEnvironments").length;
	await action("ref-1ea399", "Delete preview");
	await page.getByRole("button", { name: "Delete preview", exact: true }).click();
	await expect.element(page.getByRole("link", { name: "ref-1ea399", exact: true })).not.toBeInTheDocument();
	await expect.poll(() => f.api.requests(EnvironmentService, "listEnvironments").length).toBeGreaterThan(afterExtend);
});

test("a failed reload keeps the loaded previews on screen", async () => {
	const f = await setup();
	await expect.element(page.getByRole("link", { name: "pr-7", exact: true })).toBeVisible();
	f.state.listFails = true;
	await action("pr-7", "Extend by 24 hours");
	await expect.poll(() => f.api.requests(PreviewService, "listPreviews").length).toBeGreaterThan(1);
	await expect.element(page.getByRole("link", { name: "pr-7", exact: true })).toBeVisible();
});
