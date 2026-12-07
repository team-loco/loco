import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { OrganizationSchema } from "@gen/loco/org/v1/org_pb";
import { GitHubService, InstallationSchema, StartInstallationResponseSchema } from "@gen/loco/github/v1/github_pb";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import { ContextProvider } from "@/context/ContextProvider";
import { GitHubSetup } from "@/pages/GitHubSetup";
import { readPending, writePending } from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";
import { FakeApi, renderApp } from "../fixture";
import { githubApi, unavailable } from "./github-fixture";

vi.mock("@/lib/redirect", () => ({ redirectTo: vi.fn() }));

const AUTHORIZE = "https://github.example/login/oauth/authorize?client_id=abc&state=s1";
const INSTALL = "https://github.example/apps/loco/installations/new?state=s2";
const RETURN_TO = "/org/org-1/wks/ws-1/settings?scope=org";

function pending() {
	writePending({ state: "s1", authorizeUrl: AUTHORIZE, orgId: "org-1", returnTo: RETURN_TO });
}

async function renderSetup(api: FakeApi, query: string) {
	return await renderApp(
		<ContextProvider availableOrgs={[create(OrganizationSchema, { id: "org-1", name: "acme" })]}>
			<Routes>
				<Route path="/github/setup" element={<GitHubSetup />} />
				<Route path="/org/:orgId/wks/:workspaceId/settings" element={<h1>Organization settings</h1>} />
			</Routes>
		</ContextProvider>,
		{ api, route: `/github/setup${query}`, path: "*" },
	);
}

function completing(error?: ConnectError) {
	const { api } = githubApi();
	return api.on(GitHubService, {
		completeInstallation: () => {
			if (error !== undefined) throw error;
			return { orgId: "org-1", installation: create(InstallationSchema, { id: 42n, accountLogin: "acme" }) };
		},
		startInstallation: () =>
			create(StartInstallationResponseSchema, { installUrl: INSTALL, authorizeUrl: AUTHORIZE.replace("s1", "s2") }),
	});
}

test("the host's first redirect sends the user on to authorize with the stored link", async () => {
	pending();
	await renderSetup(completing(), "?installation_id=42&setup_action=install&state=s1");
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(AUTHORIZE);
	expect(readPending()?.installationId).toBe("42");
});

test("a connection started elsewhere asks which organization gets the account, then authorizes the installation", async () => {
	const api = completing();
	await renderSetup(api, "?installation_id=42&setup_action=install&state=from-cli");
	await expect.element(page.getByText("Connect this GitHub account to acme?")).toBeVisible();
	expect(api.requests(GitHubService, "startInstallation")).toHaveLength(0);
	await page.getByRole("button", { name: "Connect", exact: true }).click();
	await expect.poll(() => api.requests(GitHubService, "startInstallation")).toHaveLength(1);
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(AUTHORIZE.replace("s1", "s2"));
	expect(readPending()).toMatchObject({ state: "s2", installationId: "42" });
});

test("the second redirect completes the connection and returns the user to where they started", async () => {
	pending();
	writePending({ ...readPending()!, installationId: "42" });
	const api = completing();
	await renderSetup(api, "?code=c1&state=s1");
	await expect.element(page.getByRole("heading", { name: "Organization settings" })).toBeVisible();
	expect(api.requests(GitHubService, "completeInstallation")).toMatchObject([
		{ state: "s1", installationId: 42n, code: "c1" },
	]);
	expect(readPending()).toBeNull();
});

test("a different state than the stored one is an expired link and calls nothing", async () => {
	pending();
	writePending({ ...readPending()!, installationId: "42" });
	const api = completing();
	await renderSetup(api, "?code=c1&state=other");
	await expect
		.element(page.getByText("This connection link expired or was already used.", { exact: false }))
		.toBeVisible();
	expect(api.requests(GitHubService, "completeInstallation")).toHaveLength(0);
});

test.each([
	{
		name: "an account another organization owns",
		error: new ConnectError("exists", Code.AlreadyExists),
		text: "already connected to another Loco organization",
		retry: false,
	},
	{
		name: "a user who is not an admin of the account",
		error: new ConnectError("denied", Code.PermissionDenied),
		text: "Only an owner or admin of the account can",
		retry: true,
	},
	{
		name: "a state that expired",
		error: new ConnectError("gone", Code.FailedPrecondition),
		text: "expired or was already used",
		retry: true,
	},
	{
		name: "a server without the app",
		error: unavailable(),
		text: "isn't set up on this Loco server",
		retry: false,
	},
])("$name is explained in plain words", async ({ error, text, retry }) => {
	pending();
	writePending({ ...readPending()!, installationId: "42" });
	await renderSetup(completing(error), "?code=c1&state=s1");
	await expect.element(page.getByText(text, { exact: false })).toBeVisible();
	const again = page.getByRole("button", { name: "Try again", exact: true });
	if (retry) await expect.element(again).toBeVisible();
	else await expect.element(again).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Back", exact: true })).toBeVisible();
});

test("Try again starts over at the install page", async () => {
	pending();
	writePending({ ...readPending()!, installationId: "42" });
	const api = completing(new ConnectError("gone", Code.FailedPrecondition));
	await renderSetup(api, "?code=c1&state=s1");
	await page.getByRole("button", { name: "Try again", exact: true }).click();
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(INSTALL);
	expect(readPending()).toMatchObject({ state: "s2", returnTo: RETURN_TO });
});

test("a link without its parts says so", async () => {
	await renderSetup(completing(), "");
	await expect.element(page.getByText("the link is missing what it needs", { exact: false })).toBeVisible();
});
