import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { OrganizationSchema } from "@gen/loco/org/v1/org_pb";
import {
	GitHubService,
	InstallationSchema,
	InstalledAccountSchema,
	InstalledAccountStatus,
	StartInstallationResponseSchema,
} from "@gen/loco/github/v1/github_pb";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";

import { ContextProvider } from "@/context/ContextProvider";
import { GitHubSetup } from "@/pages/GitHubSetup";
import { pendingFrom, readPending, writePending } from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";
import { FakeApi, renderApp } from "../fixture";
import { githubApi, unavailable } from "./github-fixture";

vi.mock("@/lib/redirect", () => ({ redirectTo: vi.fn() }));

const AUTHORIZE = "https://github.example/login/oauth/authorize?client_id=abc&state=s1";
const NEXT_AUTHORIZE = AUTHORIZE.replace("s1", "s2");
const INSTALL = "https://github.example/apps/loco/installations/new?state=s1";
const RETURN_TO = "/org/org-1/wks/ws-1/settings?scope=org";
const AUTHORIZED = "?code=c1&state=s1";

const { AVAILABLE, CONNECTED, NOT_ADMIN, ROLE_UNKNOWN } = InstalledAccountStatus;

function startedHere(extra: { installationId?: string; installOpened?: boolean } = {}) {
	writePending(pendingFrom(AUTHORIZE, "org-1", RETURN_TO, extra));
}

async function renderSetup(api: FakeApi, query: string) {
	return await renderApp(
		<ContextProvider
			availableOrgs={[
				create(OrganizationSchema, { id: "org-1", name: "acme" }),
				create(OrganizationSchema, { id: "org-2", name: "globex" }),
			]}
		>
			<Routes>
				<Route path="/github/setup" element={<GitHubSetup />} />
				<Route path="/org/:orgId/wks/:workspaceId/settings" element={<h1>Organization settings</h1>} />
				<Route path="/org/:orgId/settings" element={<h1>Organization settings</h1>} />
			</Routes>
		</ContextProvider>,
		{ api, route: `/github/setup${query}`, path: "*" },
	);
}

/** An API whose authorized user can access accounts, installations 1, 2 and so on in order. */
function connecting(
	accounts: [login: string, status: InstalledAccountStatus][] = [],
	{
		orgId = "org-1",
		moreAccounts = false,
		authorizeError,
		completeError,
	}: { orgId?: string; moreAccounts?: boolean; authorizeError?: ConnectError; completeError?: ConnectError } = {},
) {
	const { api } = githubApi();
	return api.on(GitHubService, {
		startInstallation: () => create(StartInstallationResponseSchema, { authorizeUrl: NEXT_AUTHORIZE }),
		authorizeInstallation: () => {
			if (authorizeError !== undefined) throw authorizeError;
			return {
				orgId,
				accounts: accounts.map(([login, status], i) =>
					create(InstalledAccountSchema, { installationId: BigInt(i + 1), login, status }),
				),
				moreAccounts,
				installUrl: INSTALL,
				authorizeUrl: AUTHORIZE,
			};
		},
		completeInstallation: ({ installationId }) => {
			if (completeError !== undefined) throw completeError;
			const login = accounts[Number(installationId) - 1]?.[0] ?? "";
			return { orgId, installation: create(InstallationSchema, { id: installationId, accountLogin: login }) };
		},
	});
}

const button = (name: string) => page.getByRole("button", { name, exact: true });
const row = (login: string) => page.getByRole("listitem").filter({ hasText: login });

test("the user picks one of the accounts they administer, and returns to where they started", async () => {
	startedHere();
	const api = connecting([
		["initech", CONNECTED],
		["hooli", NOT_ADMIN],
		["umbrella", AVAILABLE],
	]);
	await renderSetup(api, AUTHORIZED);
	await expect.element(page.getByRole("heading", { name: "Connect a GitHub account to acme" })).toBeVisible();
	await expect.element(row("initech")).toMatchTextContent("Already connected");
	await expect.element(row("hooli")).toMatchTextContent("You aren't an owner");
	expect(page.getByRole("button", { name: /^Connect / }).elements()).toHaveLength(1);
	expect(api.requests(GitHubService, "authorizeInstallation")).toMatchObject([{ state: "s1", code: "c1" }]);
	expect(api.requests(GitHubService, "completeInstallation")).toHaveLength(0);

	await button("Connect umbrella").click();
	await expect.element(page.getByRole("heading", { name: "Organization settings" })).toBeVisible();
	expect(api.requests(GitHubService, "completeInstallation")).toMatchObject([{ state: "s1", installationId: 3n }]);
	expect(readPending()).toBeNull();
});

test.each([
	{ name: "no account has the app", accounts: [] },
	{ name: "the organization connected every account", accounts: [["initech", CONNECTED]] },
] satisfies { name: string; accounts: [string, InstalledAccountStatus][] }[])(
	"the install page opens by itself when $name",
	async ({ accounts }) => {
		startedHere();
		await renderSetup(connecting(accounts), AUTHORIZED);
		await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(INSTALL, { replace: true });
	},
);

test("coming back from the install page without installing shows the choice instead of sending the user again", async () => {
	startedHere({ installOpened: true });
	await renderSetup(connecting(), AUTHORIZED);
	await expect.element(page.getByText("isn't installed on any GitHub account", { exact: false })).toBeVisible();
	expect(vi.mocked(redirectTo)).not.toHaveBeenCalled();
	await button("Install on GitHub").click();
	expect(vi.mocked(redirectTo)).toHaveBeenCalledWith(INSTALL);
});

test("a user who administers none of the accounts is told who can connect them", async () => {
	startedHere();
	await renderSetup(connecting([["hooli", NOT_ADMIN]]), AUTHORIZED);
	await expect
		.element(page.getByText("Only an owner of a GitHub account can connect it.", { exact: false }))
		.toBeVisible();
	expect(vi.mocked(redirectTo)).not.toHaveBeenCalled();
	await button("Install on another account").click();
	expect(vi.mocked(redirectTo)).toHaveBeenCalledWith(INSTALL);
});

test("an account whose role GitHub withheld cannot be picked and is not called someone else's", async () => {
	startedHere();
	await renderSetup(connecting([["guarded", ROLE_UNKNOWN]]), AUTHORIZED);
	await expect.element(row("guarded")).toMatchTextContent("Role not confirmed by GitHub");
	await expect.element(page.getByText("GitHub refused to tell Loco your role", { exact: false })).toBeVisible();
	expect(page.getByRole("button", { name: /^Connect / }).elements()).toHaveLength(0);
});

test("a list that leaves accounts out says so", async () => {
	startedHere();
	await renderSetup(connecting([["umbrella", AVAILABLE]], { moreAccounts: true }), AUTHORIZED);
	await expect.element(page.getByText("The list holds at most 100.", { exact: false })).toBeVisible();
});

test("after an install the user authorizes again, and the new account connects without asking", async () => {
	startedHere({ installOpened: true });
	const first = await renderSetup(connecting(), "?installation_id=2&setup_action=install&state=s1");
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(AUTHORIZE, { replace: true });
	await first.unmount();

	const api = connecting([
		["initech", AVAILABLE],
		["umbrella", AVAILABLE],
	]);
	await renderSetup(api, "?code=c2&state=s1");
	await expect.element(page.getByRole("heading", { name: "Organization settings" })).toBeVisible();
	expect(api.requests(GitHubService, "completeInstallation")).toMatchObject([{ installationId: 2n }]);
});

test("a connection from the CLI names its organization and connects nothing until the user picks", async () => {
	const api = connecting([["umbrella", AVAILABLE]], { orgId: "org-2" });
	await renderSetup(api, "?code=c1&state=from-cli");
	await expect.element(page.getByRole("heading", { name: "Connect a GitHub account to globex" })).toBeVisible();
	expect(api.requests(GitHubService, "completeInstallation")).toHaveLength(0);
	await button("Connect umbrella").click();
	await expect
		.poll(() => api.requests(GitHubService, "completeInstallation"))
		.toMatchObject([{ state: "from-cli", installationId: 1n }]);
});

test("a connection from the CLI without an account waits for the user before the install page", async () => {
	await renderSetup(connecting([], { orgId: "org-2" }), "?code=c1&state=s1");
	await expect.element(page.getByRole("heading", { name: "Connect a GitHub account to globex" })).toBeVisible();
	expect(vi.mocked(redirectTo)).not.toHaveBeenCalled();
	await button("Install on GitHub").click();
	expect(vi.mocked(redirectTo)).toHaveBeenCalledWith(INSTALL);
	expect(readPending()).toMatchObject({ state: "s1", orgId: "org-2", authorizeUrl: AUTHORIZE });
});

test("an install that began outside the dashboard asks which organization gets the account", async () => {
	const api = connecting();
	await renderSetup(api, "?installation_id=42&setup_action=install");
	await expect.element(page.getByText("Connect this GitHub account to acme?")).toBeVisible();
	expect(api.requests(GitHubService, "startInstallation")).toHaveLength(0);
	await button("Connect").click();
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(NEXT_AUTHORIZE);
	expect(readPending()).toMatchObject({ state: "s2", orgId: "org-1", installationId: "42" });
});

test("cancelling on GitHub offers another try and the way back", async () => {
	startedHere();
	const api = connecting();
	await renderSetup(api, "?error=access_denied&error_description=denied&state=s1");
	await expect.element(page.getByText("You cancelled on GitHub", { exact: false })).toBeVisible();
	await button("Try again").click();
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(NEXT_AUTHORIZE);
	expect(readPending()).toMatchObject({ state: "s2", returnTo: RETURN_TO });
	await button("Back").click();
	await expect.element(page.getByRole("heading", { name: "Organization settings" })).toBeVisible();
	expect(api.requests(GitHubService, "authorizeInstallation")).toHaveLength(0);
});

test.each([
	{ name: "cancelled", query: "?error=access_denied&state=from-cli", text: "You cancelled on GitHub" },
	{ name: "expired", query: "?code=c1&state=from-cli", text: "expired or was already used" },
])(
	"a connection from the CLI that is $name points back to the command instead of another organization",
	async ({ query, text }) => {
		const api = connecting([], { authorizeError: new ConnectError("gone", Code.FailedPrecondition) });
		await renderSetup(api, query);
		await expect.element(page.getByText(text, { exact: false })).toBeVisible();
		await expect.element(page.getByText("from the loco command, run it again", { exact: false })).toBeVisible();
		await expect.element(button("Try again")).not.toBeInTheDocument();
		await button("Back").click();
		await expect.element(page.getByRole("heading", { name: "Organization settings" })).toBeVisible();
		expect(api.requests(GitHubService, "startInstallation")).toHaveLength(0);
	},
);

test("an expired link says so and can start again", async () => {
	startedHere();
	await renderSetup(connecting([], { authorizeError: new ConnectError("gone", Code.FailedPrecondition) }), AUTHORIZED);
	await expect.element(page.getByText("expired or was already used", { exact: false })).toBeVisible();
	await button("Try again").click();
	await expect.poll(() => vi.mocked(redirectTo)).toHaveBeenCalledWith(NEXT_AUTHORIZE);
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
		text: "You need to be an owner of the account on GitHub",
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
	startedHere();
	await renderSetup(connecting([["umbrella", AVAILABLE]], { completeError: error }), AUTHORIZED);
	await button("Connect umbrella").click();
	await expect.element(page.getByText(text, { exact: false })).toBeVisible();
	const again = page.getByRole("button", { name: "Try again", exact: true });
	if (retry) await expect.element(again).toBeVisible();
	else await expect.element(again).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Back", exact: true })).toBeVisible();
});

test("a link without its parts says so", async () => {
	await renderSetup(connecting(), "");
	await expect.element(page.getByText("the link is missing what it needs", { exact: false })).toBeVisible();
});
