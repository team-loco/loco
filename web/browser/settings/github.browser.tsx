import { Code, ConnectError } from "@connectrpc/connect";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { GitHubSection } from "@/pages/settings/GitHubSection";
import { renderApp } from "../fixture";
import { githubApi } from "../github/github-fixture";

const WEB = {
	resourceId: "res-1",
	resourceName: "web",
	resourceType: ResourceType.SERVICE,
	workspaceName: "Storefront",
	environmentId: "env-1",
	environmentName: "production",
	repository: "acme/web",
};

const disconnectButton = (login: string) => page.getByRole("button", { name: `Disconnect ${login}`, exact: true });
const dialog = page.getByRole("alertdialog");
const confirmButton = dialog.getByRole("button", { name: "Disconnect", exact: true });

/** The organization's GitHub settings with two connected accounts, whose list drops a disconnected one. */
async function renderSection(
	affected: { sources: (typeof WEB)[]; totalCount: number } | ConnectError,
	canWrite = true,
) {
	const connected = [
		{ id: 7n, accountLogin: "acme" },
		{ id: 8n, accountLogin: "globex" },
	];
	const { api } = githubApi();
	api.on(GitHubService, {
		listInstallations: () => ({ installations: connected, configured: true }),
		listInstallationSources: () => {
			if (affected instanceof ConnectError) throw affected;
			return affected;
		},
		disconnectInstallation: ({ installationId }) => {
			connected.splice(
				connected.findIndex((installation) => installation.id === installationId),
				1,
			);
			return {};
		},
	});
	await renderApp(<GitHubSection orgId="org-1" canWrite={canWrite} />, { api });
	await expect.element(page.getByText("globex", { exact: true })).toBeVisible();
	return api;
}

test("disconnecting lists what loses its repository, then removes only the chosen account", async () => {
	const api = await renderSection({ sources: [WEB], totalCount: 1 });
	await disconnectButton("globex").click();

	const row = dialog.getByRole("listitem");
	await expect.element(row.getByText("web", { exact: true })).toBeVisible();
	await expect.element(row.getByText("Storefront", { exact: true })).toBeVisible();
	await expect.element(row.getByText("production", { exact: true })).toBeVisible();
	expect(api.requests(GitHubService, "disconnectInstallation")).toHaveLength(0);
	await confirmButton.click();

	await expect.element(page.getByText("globex", { exact: true })).not.toBeInTheDocument();
	await expect.element(dialog).not.toBeInTheDocument();
	await expect.element(page.getByText("acme", { exact: true })).toBeVisible();
	expect(api.requests(GitHubService, "disconnectInstallation")).toMatchObject([{ orgId: "org-1", installationId: 8n }]);
});

test("the dialog counts the saved repositories it does not list", async () => {
	await renderSection({ sources: [WEB], totalCount: 13 });
	await disconnectButton("acme").click();
	await expect.element(dialog.getByText("Not listed: 12 saved repositories", { exact: false })).toBeVisible();
});

test("the dialog says when the person can see none of the affected services", async () => {
	await renderSection({ sources: [], totalCount: 3 });
	await disconnectButton("acme").click();
	await expect
		.element(dialog.getByText("you don't have access to will lose 3 saved repositories", { exact: false }))
		.toBeVisible();
	await expect.element(confirmButton).toBeEnabled();
});

test("nothing can be disconnected while what it affects is unknown", async () => {
	const api = await renderSection(new ConnectError("Sources unavailable", Code.Unavailable));
	await disconnectButton("acme").click();
	await expect
		.element(dialog.getByText("Couldn’t load the services and jobs that use it", { exact: true }))
		.toBeVisible();
	await expect.element(confirmButton).toBeDisabled();
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	expect(api.requests(GitHubService, "disconnectInstallation")).toHaveLength(0);
});

test("a person without write cannot disconnect an account", async () => {
	await renderSection({ sources: [], totalCount: 0 }, false);
	await expect.element(disconnectButton("acme")).not.toBeInTheDocument();
});
