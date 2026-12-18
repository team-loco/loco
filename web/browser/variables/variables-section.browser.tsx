import { useQuery } from "@connectrpc/connect-query";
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

function Section() {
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
				canReadWorkspace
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
			listResourceOutputs: () => ({ resources: [] }),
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
