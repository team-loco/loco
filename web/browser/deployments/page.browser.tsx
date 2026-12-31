import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { Deployments } from "@/pages/Deployments";

import { base, dashboardApi, desktop } from "../dashboard/dashboard-fixture";
import { renderConsole } from "../fixture";

test("an environment without deployments is named under All", async () => {
	await page.viewport(...desktop);
	const api = dashboardApi()
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "wks-1", slug: "staging", name: "Staging" }],
			}),
		})
		.on(DeploymentService, { listDeployments: () => ({ deployments: [] }) });
	await renderConsole(<Deployments />, {
		api,
		route: `${base}/deployments?env=staging`,
		path: "/org/:orgId/wks/:workspaceId/deployments",
	});
	await expect.element(page.getByText("No deployments in Staging")).toBeVisible();
});
