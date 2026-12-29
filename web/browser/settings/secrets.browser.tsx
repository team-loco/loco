import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { SecretSchema, SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Secrets } from "@/pages/Secrets";
import { FakeApi, renderConsole } from "../fixture";

const base = "/org/org-1/wks/ws-1";
function fixture(empty = false) {
	const secrets = empty
		? []
		: [
				create(SecretSchema, {
					name: "DATABASE_URL",
					usedBy: [{ resourceId: "res-1", resourceSlug: "api" }],
				}),
				create(SecretSchema, { name: "STRIPE_KEY" }),
			];
	return new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Owner" } }) })
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "Acme" }] }) })
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "Shared" } }),
			listWorkspaceMembers: () => ({}),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", name: "production", slug: "production" }],
			}),
		})
		.on(SecretService, { listSecrets: () => ({ secrets }), setSecrets: () => ({}), deleteSecrets: () => ({}) });
}
async function setup(api = fixture(), route = `${base}/secrets?env=production`) {
	await page.viewport(1280, 900);
	return await renderConsole(
		<Routes>
			<Route index element={<h1>Workspace</h1>} />
			<Route path="secrets" element={<Secrets />} />
		</Routes>,
		{ api, route, path: "/org/:orgId/wks/:workspaceId/*" },
	);
}
const dialog = (name: string) => page.getByRole("dialog", { name, exact: true });

test("Secrets navigation keeps its environment and new-secret validation normalizes names and reveals only typed values", async () => {
	const api = fixture(true);
	const { router } = await setup(api, `${base}?env=production`);
	await page.getByRole("link", { name: "Secrets", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "No secrets in production", exact: true })).toBeVisible();
	expect(router.state.location.pathname).toBe(`${base}/secrets`);
	expect(new URLSearchParams(router.state.location.search).get("env")).toBe("production");
	await expect.element(page.getByRole("columnheader", { name: "Used by", exact: true })).toBeVisible();
	await expect.element(page.getByRole("textbox", { name: "Search secrets", exact: true })).toBeVisible();
	await expect
		.element(
			page.getByText("Sealed when you save, and never shown again. Reference one with ${{ secrets.NAME }}.", {
				exact: true,
			}),
		)
		.toBeVisible();
	await page.getByRole("button", { name: "New secret", exact: true }).first().click();
	const form = dialog("New secret in production");
	const name = form.getByRole("textbox", { name: "Name", exact: true });
	await name.fill("database-url");
	await expect.element(name).toHaveValue("database_url");
	await name.fill("DATABASE-URL");
	await expect.element(name).toHaveValue("DATABASE_URL");
	await expect
		.element(form.getByText("Refer to it from a resource’s variables as ${{ secrets.DATABASE_URL }}.", { exact: true }))
		.toBeVisible();
	await expect
		.element(form.getByText("You won’t be able to see this value again after you save.", { exact: true }))
		.toBeVisible();
	const createButton = form.getByRole("button", { name: "Create secret", exact: true });
	await expect.element(createButton).toBeDisabled();
	const value = form.getByLabelText("Value", { exact: true });
	await value.fill("postgres://app:synthetic@db/app");
	await expect.element(value).toHaveAttribute("type", "password");
	await form.getByRole("button", { name: "Show what you typed", exact: true }).click();
	await expect.element(value).toHaveAttribute("type", "text");
	await createButton.click();
	await expect.element(form).not.toBeInTheDocument();
	expect(api.requests(SecretService, "setSecrets")).toMatchObject([
		{ environmentId: "env-1", values: { DATABASE_URL: "postgres://app:synthetic@db/app" } },
	]);
});

test("existing secrets reject duplicate names, copy references and explain update and delete effects", async () => {
	await setup();
	await page.getByRole("button", { name: "New secret", exact: true }).click();
	await dialog("New secret in production").getByRole("textbox", { name: "Name", exact: true }).fill("DATABASE_URL");
	await expect
		.element(
			dialog("New secret in production").getByText("DATABASE_URL already exists in production.", { exact: true }),
		)
		.toBeVisible();
	await dialog("New secret in production").getByRole("button", { name: "Cancel", exact: true }).click();
	const actions = page.getByRole("button", { name: "Actions for DATABASE_URL", exact: true });
	await actions.click();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		await page.getByRole("menuitem", { name: "Copy reference", exact: true }).click();
		expect(copy).toHaveBeenLastCalledWith("${{ secrets.DATABASE_URL }}");
	} finally {
		copy.mockRestore();
	}
	await actions.click();
	await page.getByRole("menuitem", { name: "Update value", exact: true }).click();
	await expect
		.element(
			dialog("Update DATABASE_URL").getByText("api gets the new value on its next deploy or restart.", { exact: true }),
		)
		.toBeVisible();
	await dialog("Update DATABASE_URL").getByRole("button", { name: "Cancel", exact: true }).click();
	await page.getByRole("button", { name: "Actions for STRIPE_KEY", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	await expect
		.element(
			page
				.getByRole("alertdialog", { name: "Delete STRIPE_KEY?", exact: true })
				.getByText("No resource refers to STRIPE_KEY. This can’t be undone.", { exact: true }),
		)
		.toBeVisible();
});

test("env import previews found and replaced names while search persists in the URL across remount", async () => {
	const api = fixture();
	const rendered = await setup(api);
	await page.getByRole("button", { name: "Import .env", exact: true }).click();
	const form = dialog("Import .env into production");
	const text = form.getByRole("textbox", { name: ".env contents", exact: true });
	await text.fill("lower=1");
	await expect.element(form.getByText("1 found", { exact: true })).toBeVisible();
	await text.fill("# billing\nSTRIPE_NEW=sk_test\nDATABASE_URL=postgres://app:third@db/app");
	await expect.element(form.getByText("2 found, 1 replace existing", { exact: true })).toBeVisible();
	await form.getByRole("button", { name: "Cancel", exact: true }).click();
	const search = () => page.getByRole("textbox", { name: "Search secrets", exact: true });
	await search().fill("api");
	await expect.poll(() => new URLSearchParams(rendered.router.state.location.search).get("q")).toBe("api");
	const route = `${base}/secrets${rendered.router.state.location.search}`;
	await rendered.unmount();
	const next = await setup(api, route);
	await expect.element(search()).toHaveValue("api");
	await expect.element(page.getByRole("row").filter({ hasText: "STRIPE_KEY" })).not.toBeInTheDocument();
	await expect.element(page.getByRole("row").filter({ hasText: "DATABASE_URL" })).toBeVisible();
	await search().fill("nothing-here");
	await expect.element(page.getByText("No secrets match.", { exact: true })).toBeVisible();
	await search().fill("");
	await expect.poll(() => new URLSearchParams(next.router.state.location.search).has("q")).toBe(false);
});

test("slash focuses page search and allows immediate typing", async () => {
	await setup();
	const search = page.getByRole("textbox", {
		name: "Search secrets",
		exact: true,
	});
	await expect.element(search).toBeVisible();
	if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
	await userEvent.keyboard("/checkout");
	await expect.element(search).toHaveFocus();
	await expect.element(search).toHaveValue("checkout");
	await userEvent.keyboard("/");
	await expect.element(search).toHaveValue("checkout/");
});

test("retrying the environments keeps the error and its Retry button until the request settles", async () => {
	const api = fixture();
	const failedRetry = api.hold<Record<string, never>>();
	const recoveredRetry = api.hold<{
		environments: { id: string; workspaceId: string; name: string; slug: string }[];
	}>();
	let reads = 0;
	api.on(EnvironmentService, {
		listEnvironments: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("store is down", Code.Internal);
			if (reads === 2) return await failedRetry.response;
			return await recoveredRetry.response;
		},
	});
	await setup(api);
	const error = page.getByRole("alert");
	const retry = page.getByRole("button", { name: "Retry", exact: true });
	const retrying = page.getByRole("button", { name: /Retrying$/ });
	await expect.element(error).toMatchTextContent("Couldn’t load environments");
	await retry.click();
	await expect.poll(() => reads).toBe(2);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load environments");
	failedRetry.fail(new ConnectError("store is down", Code.Internal));
	await expect.element(retry).toBeEnabled();
	await retry.click();
	await expect.poll(() => reads).toBe(3);
	await expect.element(retrying).toHaveAttribute("aria-busy", "true");
	await expect.element(error).toMatchTextContent("Couldn’t load environments");
	recoveredRetry.release({
		environments: [{ id: "env-1", workspaceId: "ws-1", name: "production", slug: "production" }],
	});
	await expect.element(page.getByText("DATABASE_URL", { exact: true })).toBeVisible();
	await expect.element(error).not.toBeInTheDocument();
});
