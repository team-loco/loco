import { OrgService } from "@gen/loco/org/v1/org_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { dashboardApi, desktop, setup } from "./dashboard-fixture";

test("New resource stays disabled until the workspace limit is known", async () => {
	const api = dashboardApi();
	const held = api.hold<{ limits: { limits: { resourcesPerWorkspace: number } } }>();
	api.on(OrgService, { getOrgLimits: async () => await held.response });
	await setup("resources", desktop, api);
	const action = page.getByRole("button", { name: "New resource", exact: true });
	await expect.element(action).toBeDisabled();
	held.release({ limits: { limits: { resourcesPerWorkspace: 100 } } });
	await expect.element(action).toBeEnabled();
});
