import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Route, Routes } from "react-router";
import { expect, onTestFinished, test, vi } from "vitest";
import { page } from "vitest/browser";

import { BASE_URL } from "@/auth/connect-transport";
import { Dashboard } from "@/pages/Dashboard";
import { Observability } from "@/pages/Observability";
import { Resources } from "@/pages/Resources";

import { renderConsole } from "../fixture";
import { base, dashboardApi, desktop } from "./dashboard-fixture";

function emptyApi() {
	return dashboardApi()
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					resourceCount: 0,
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "wks-1", slug: "staging", name: "staging" }],
			}),
		})
		.on(ResourceService, { listWorkspaceResources: () => ({ resources: [], totalCount: 0 }) })
		.on(GitHubService, { listInstallations: () => ({ configured: true }) });
}

function scopes(api: ReturnType<typeof emptyApi>, entityType: EntityType, granted: Scope[]) {
	const entityId = entityType === EntityType.ORGANIZATION ? "org-1" : "wks-1";
	return api.on(TokenService, {
		getScopes: () => ({ scopes: granted.map((scope) => ({ entityType, entityId, scope })) }),
	});
}

async function open(path: string, api = emptyApi()) {
	await page.viewport(...desktop);
	localStorage.setItem("loco:active-org:v1", "org-1");
	localStorage.setItem("loco:active-workspace:v1", "wks-1");
	const route = `${base}${path}`;
	history.replaceState(null, "", route);
	return await renderConsole(
		<Routes>
			<Route index element={<Dashboard />} />
			<Route path="resources" element={<Resources />} />
			<Route path="observability" element={<Observability />} />
		</Routes>,
		{ api, route, path: "/org/:orgId/wks/:workspaceId/*" },
	);
}

const heading = () => page.getByRole("heading", { name: "Create your first resource" });
const link = (name: RegExp) => page.getByRole("link", { name });

for (const path of ["?env=staging", "/resources?env=staging"]) {
	test(`${path} links each resource type to its create flow in the active environment`, async () => {
		await open(path);
		await expect.element(heading()).toBeVisible();
		const flows: [RegExp, Record<string, string>][] = [
			[/^Service from a repository/, { new: "1", from: "repository" }],
			[/^Service from a container image/, { new: "1" }],
			[/^Job/, { new: "job" }],
			[/^Bucket/, { new: "bucket" }],
		];
		for (const [name, params] of flows) {
			const href = new URL(link(name).element().getAttribute("href") ?? "", location.origin);
			expect(href.pathname).toBe(`${base}/resources`);
			expect(Object.fromEntries(href.searchParams)).toEqual({ env: "staging", ...params });
		}
	});
}

test("the repository link opens the new service dialog on the repository source", async () => {
	await open("?env=staging");
	await link(/^Service from a repository/).click();
	const dialog = page.getByRole("dialog", { name: "New resource", exact: true });
	await expect
		.element(dialog.getByRole("button", { name: "Repository", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
});

test("each copy button copies its command for this installation", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	await open("?env=staging");
	const origin = window.location.origin;
	const copies: [string, string][] = [
		["Copy command: Install the CLI", `curl -fsSL ${origin}/install.sh | sh`],
		["Copy command: Sign in", `loco login --host ${BASE_URL} --web-host ${origin}`],
		["Copy command: Choose this workspace", "loco use org-1/wks-1"],
		["Copy command: Deploy from your app's folder", "loco deploy --port 8080"],
		["Copy prompt", `Deploy my app to Loco: ${origin}/skills.md`],
	];
	for (const [name, text] of copies) {
		await page.getByRole("button", { name, exact: true }).click();
		expect(copy).toHaveBeenLastCalledWith(text);
	}
});

const UNAVAILABLE: [string, () => ReturnType<typeof emptyApi>, string][] = [
	[
		"a server without GitHub",
		() => emptyApi().on(GitHubService, { listInstallations: () => ({ configured: false }) }),
		"Deploying from a repository isn't set up on this Loco server.",
	],
	[
		"a writer outside the organization",
		() => scopes(emptyApi(), EntityType.WORKSPACE, [Scope.READ, Scope.WRITE]),
		"Only members of the organization can build from a repository.",
	],
];

for (const [name, api, reason] of UNAVAILABLE) {
	test(`${name} gets a disabled repository choice with the reason`, async () => {
		await open("?env=staging", api());
		await expect.element(page.getByText(reason, { exact: true })).toBeVisible();
		await expect.element(link(/^Service from a repository/)).toHaveAttribute("aria-disabled", "true");
		await expect.element(link(/^Job/)).toHaveAttribute("href");
	});
}

for (const path of ["?env=staging", "/resources?env=staging"]) {
	test(`${path} tells a caller without write access why nothing can be created`, async () => {
		await open(path, scopes(emptyApi(), EntityType.WORKSPACE, [Scope.READ]));
		await expect.element(page.getByRole("heading", { name: "You can't create resources here" })).toBeVisible();
	});
}

for (const view of ["logs", "metrics", "traces"]) {
	test(`empty ${view} leads to the dashboard`, async () => {
		const { router } = await open(`/observability?view=${view}&env=staging`);
		await expect.element(page.getByRole("heading", { name: `No ${view} yet` })).toBeVisible();
		await link(/^Create a resource$/).click();
		await expect.element(heading()).toBeVisible();
		expect(router.state.location.pathname).toBe(base);
	});
}

/** The workspace's only resource is outside the active environment. */
const elsewhere = () =>
	emptyApi().on(ResourceService, {
		getResource: () => ({
			resource: { id: "res-1", workspaceId: "wks-1", slug: "web", name: "web" },
		}),
		listWorkspaceResources: (req) =>
			req.environmentId === ""
				? {
						resources: [{ id: "res-1", workspaceId: "wks-1", slug: "web", name: "web" }],
						totalCount: 1,
					}
				: { resources: [], totalCount: 0 },
	});

test("metrics name an environment without the filtered resource, then one without any", async () => {
	const { router } = await open("/observability?view=metrics&env=staging&q=resource:web", elsewhere());
	await expect.element(page.getByRole("heading", { name: "Selected resources aren't in staging" })).toBeVisible();
	await page.getByRole("button", { name: "Clear filters", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "No resources in staging" })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe(null);
});

test("metrics show a failed check for resources in other environments and retry it", async () => {
	let failing = true;
	const api = elsewhere().on(ResourceService, {
		listWorkspaceResources: (req) => {
			if (req.environmentId === "" && failing) throw new ConnectError("database offline", Code.Internal);
			return { resources: [], totalCount: 0 };
		},
	});
	await open("/observability?view=metrics&env=staging", api);
	await expect.element(page.getByRole("heading", { name: "Couldn’t load resources" })).toBeVisible();
	failing = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "No metrics yet" })).toBeVisible();
});
