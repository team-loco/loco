import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { base, environmentId, renderShell, shellApi, workspaceId } from "../shell/controls-fixture";

test("an environment holding only a deleted volume says why it cannot be deleted", async () => {
	const held = { id: environmentId, workspaceId, name: "staging", slug: "staging" };
	const api = shellApi()
		.on(ConfigService, { getConfig: () => ({ volumeRetention: { seconds: 172_800n } }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ ...held, deletable: false, deployedResourceCount: 1n }],
			}),
		});
	await renderShell(`${base}/settings?scope=workspace`, api);
	const remove = page.getByRole("button", { name: "Delete staging", exact: true });
	await expect.element(remove).toBeDisabled();
	await page.elementLocator(remove.element().parentElement!).hover();
	await expect
		.element(
			page.getByText("staging still has 1 service, job, volume or bucket. A deleted volume counts for 48 hours."),
		)
		.toBeVisible();
});
