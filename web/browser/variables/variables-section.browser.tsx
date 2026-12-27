import { useQuery } from "@connectrpc/connect-query";
import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { getResourceEnv } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { useState } from "react";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ContextProvider } from "@/context/ContextProvider";
import { VariablesSection } from "@/pages/resource/VariablesSection";
import type { SettingsDraft } from "@/pages/resource/settings-draft";

import { FakeApi, renderApp } from "../fixture";

function Section({ canReadWorkspace = true }: { canReadWorkspace?: boolean }) {
	const [draft, setDraft] = useState<SettingsDraft>({});
	const envQuery = useQuery(getResourceEnv, { resourceId: "res-1", environmentId: "env-1" });
	return (
		<ContextProvider>
			<VariablesSection
				workspaceId="wks-1"
				resourceId="res-1"
				resourceSlug="web"
				managed={false}
				configured
				differingRegions={[]}
				environmentId="env-1"
				draft={draft}
				envQuery={envQuery}
				canWrite
				canReadWorkspace={canReadWorkspace}
				onChange={(patch) => {
					setDraft((current) => ({ ...current, ...patch }));
				}}
			/>
		</ContextProvider>
	);
}

async function renderSection() {
	const api = new FakeApi()
		.on(TokenService, {
			getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({ environments: [{ id: "env-1", slug: "production", name: "production" }] }),
		})
		.on(SecretService, { listSecrets: () => ({ secrets: [{ name: "SESSION_KEY" }] }) })
		.on(ResourceService, {
			getResourceEnv: () => ({ env: { LOG_LEVEL: "info" } }),
			listResourceOutputs: () => ({
				resources: [
					{
						resourceId: "res-1",
						resourceSlug: "web",
						outputs: [{ key: "PRIVATE_HOST", value: "web", builtIn: true }],
					},
				],
			}),
		});
	await renderApp(<Section />, {
		api,
		route: "/org/org-1/wks/wks-1?env=production",
		path: "/org/:orgId/wks/:workspaceId",
	});
	await expect.element(page.getByLabelText("Value of LOG_LEVEL")).toHaveValue("info");
	await page.getByRole("button", { name: "Add", exact: true }).click();
}

test("choosing a reference for a new variable keeps the value already typed in its row", async () => {
	await renderSection();
	await userEvent.fill(page.getByLabelText("Value of new variable"), "keep-me");
	await page.getByRole("button", { name: "Add reference" }).click();
	await page.getByRole("option", { name: "SESSION_KEY secret" }).click();
	await expect.element(page.getByLabelText("Name of SESSION_KEY")).toHaveValue("SESSION_KEY");
	await expect.element(page.getByLabelText("Value of SESSION_KEY")).toHaveValue("keep-me");
});

test("choosing a suggested name for a new variable fills its value with the reference", async () => {
	await renderSection();
	await userEvent.click(page.getByLabelText("Name of new variable"));
	await userEvent.keyboard("session{ArrowDown}{Enter}");
	await expect.element(page.getByLabelText("Name of SESSION_KEY")).toHaveValue("SESSION_KEY");
	await expect.element(page.getByLabelText("Value of SESSION_KEY")).toHaveValue("${{ secrets.SESSION_KEY }}");
});

const references = {
	API_URL: "${{ api.PRIVATE_URL }}",
	SESSION: "${{ secrets.SESSION_KEY }}",
	S3_SECRET: "${{ uploads.S3_SECRET_ACCESS_KEY }}",
};
const secrets = { secrets: [{ name: "SESSION_KEY" }] };
const outputs = {
	resources: [
		{
			resourceId: "res-2",
			resourceSlug: "api",
			outputs: [{ key: "PRIVATE_URL", value: "http://api:8080", builtIn: true }],
		},
		{
			resourceId: "res-3",
			resourceSlug: "uploads",
			outputs: [{ key: "S3_SECRET_ACCESS_KEY", value: "", builtIn: true, secret: true }],
		},
	],
};

function referencesApi() {
	return new FakeApi()
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({ environments: [{ id: "env-1", slug: "production", name: "production" }] }),
		})
		.on(SecretService, { listSecrets: () => secrets })
		.on(ResourceService, { getResourceEnv: () => ({ env: references }), listResourceOutputs: () => outputs });
}

const route = { route: "/org/org-1/wks/wks-1?env=production", path: "/org/:orgId/wks/:workspaceId" };
const text = (value: string) => page.getByText(value, { exact: true });

test("a variable says its reference is loading until the secrets and resources have loaded", async () => {
	const api = referencesApi();
	const heldSecrets = api.hold<typeof secrets>();
	const heldOutputs = api.hold<typeof outputs>();
	api
		.on(SecretService, { listSecrets: async () => await heldSecrets.response })
		.on(ResourceService, { listResourceOutputs: async () => await heldOutputs.response });
	await renderApp(<Section />, { api, ...route });
	await expect.element(text("Loading secrets…")).toBeVisible();
	await expect.element(text("Loading resources…")).toHaveLength(2);
	heldSecrets.release(secrets);
	heldOutputs.release(outputs);
	await expect.element(text("secret in production, value hidden")).toBeVisible();
	await expect.element(text("→ http://api:8080")).toBeVisible();
	await expect.element(text("→ ••••")).toBeVisible();
});

test("a variable says its secrets or resources couldn't load", async () => {
	const down = () => {
		throw new ConnectError("down", Code.Unavailable);
	};
	const api = referencesApi()
		.on(SecretService, { listSecrets: down })
		.on(ResourceService, { listResourceOutputs: down });
	await renderApp(<Section />, { api, ...route });
	await expect.element(text("Preview unavailable: couldn’t load secrets")).toBeVisible();
	await expect.element(text("Preview unavailable: couldn’t load resources")).toHaveLength(2);
});

test("a variable says its preview needs read access to the workspace", async () => {
	await renderApp(<Section canReadWorkspace={false} />, { api: referencesApi(), ...route });
	await expect.element(text("Preview unavailable: needs read access to this workspace")).toHaveLength(3);
});

test("a reference to the resource's own variable previews the value in the form", async () => {
	await renderSection();
	await userEvent.fill(page.getByLabelText("Value of LOG_LEVEL"), "debug");
	await userEvent.fill(page.getByLabelText("Name of new variable"), "HOST");
	await userEvent.fill(page.getByLabelText("Value of HOST"), "${{ api.PRIVATE_HOST }}");
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await userEvent.fill(page.getByLabelText("Name of new variable"), "COPY");
	await userEvent.fill(page.getByLabelText("Value of COPY"), "${{ web.LOG_LEVEL }}");
	await expect.element(text("→ debug")).toBeVisible();
	await userEvent.fill(page.getByLabelText("Value of COPY"), "${{ web.HOST }}");
	await expect.element(text("→ ${{ api.PRIVATE_HOST }}")).toBeVisible();
	await page.getByRole("button", { name: "Remove HOST" }).click();
	await expect.element(text("web doesn’t provide HOST")).toBeVisible();
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await userEvent.fill(page.getByLabelText("Name of new variable"), "PRIVATE_HOST");
	await userEvent.fill(page.getByLabelText("Value of PRIVATE_HOST"), "mine");
	await userEvent.fill(page.getByLabelText("Value of COPY"), "${{ web.PRIVATE_HOST }}");
	await expect.element(text("→ web")).toBeVisible();
});

test("a reference to the resource's own saved variable previews its value when the saved variables couldn't load", async () => {
	const api = referencesApi().on(ResourceService, {
		getResourceEnv: () => {
			throw new ConnectError("down", Code.Unavailable);
		},
		listResourceOutputs: () => ({
			resources: [{ resourceId: "res-1", resourceSlug: "web", outputs: [{ key: "LOG_LEVEL", value: "info" }] }],
		}),
	});
	await renderApp(<Section />, { api, ...route });
	await expect.element(page.getByRole("alert")).toMatchTextContent("Down.");
	await page.getByRole("button", { name: "Add", exact: true }).click();
	await userEvent.fill(page.getByLabelText("Name of new variable"), "COPY");
	await userEvent.fill(page.getByLabelText("Value of COPY"), "${{ web.LOG_LEVEL }}");
	await expect.element(text("→ info")).toBeVisible();
});
