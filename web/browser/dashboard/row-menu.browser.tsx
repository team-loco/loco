import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import {
	DeploymentPlacementSchema,
	DeploymentSchema,
	DeploymentService,
	DeploymentTrigger,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import {
	EnvironmentStatusSchema,
	RegionStatusSchema,
	ResourceSchema,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { DashboardRowMenu } from "@/pages/dashboard/DashboardRowMenu";
import { envResource } from "@/pages/dashboard/useDashboardData";

import { FakeApi, renderApp } from "../fixture";

import { dashboardApi, longName, setup } from "./dashboard-fixture";

const environmentId = "env-production";
const workspaceId = "wks-1";

const running = create(DeploymentSchema, {
	id: "dep-running",
	resourceId: "res-svc-1",
	environmentId,
	createdAt: timestampFromDate(new Date("2026-11-01T10:00:00Z")),
	placements: [
		create(DeploymentPlacementSchema, {
			region: "us-west",
			live: true,
			status: PlacementStatus.RUNNING,
		}),
	],
});

const failed = create(DeploymentSchema, {
	id: "dep-failed",
	resourceId: "res-svc-1",
	environmentId,
	createdAt: timestampFromDate(new Date("2026-11-02T10:00:00Z")),
	placements: [
		create(DeploymentPlacementSchema, {
			region: "us-west",
			live: false,
			status: PlacementStatus.FAILED,
		}),
	],
});

const resource = create(ResourceSchema, {
	id: "res-svc-1",
	workspaceId,
	slug: "svc-1",
	name: "svc-1",
	environmentStatuses: [
		create(EnvironmentStatusSchema, {
			environmentId,
			status: ResourceStatus.HEALTHY,
			regions: [
				create(RegionStatusSchema, {
					region: "us-west",
					status: ResourceStatus.HEALTHY,
					desiredReplicas: 1,
					readyReplicas: 1,
					deploymentId: running.id,
				}),
			],
		}),
	],
});

async function chooseRestart() {
	await page.getByRole("button", { name: "Actions for svc-1" }).click();
	const restart = page.getByRole("menuitem", { name: /^Restart/ });
	await expect.element(restart).toBeEnabled();
	await restart.click();
	return page.getByRole("dialog", { name: "Restart svc-1" });
}

test("a cancelled restart sends nothing and reopening it at once restarts once", async () => {
	const api = new FakeApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: [
					{
						scope: Scope.WRITE,
						entityType: EntityType.WORKSPACE,
						entityId: workspaceId,
					},
				],
			}),
		})
		.on(DeploymentService, { createDeployment: () => ({}) });
	await renderApp(
		<DashboardRowMenu
			item={envResource(resource, [running, failed], environmentId)}
			orgId="org-1"
			workspaceId={workspaceId}
			envName="production"
		/>,
		{ api },
	);

	const first = await chooseRestart();
	await expect.element(first).toBeVisible();
	await first.getByRole("button", { name: "Cancel" }).click();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);

	const second = await chooseRestart();
	await second.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(second).not.toBeInTheDocument();

	const sent = api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(1);
	expect(sent[0]).toMatchObject({
		resourceId: "res-svc-1",
		environmentId,
		regions: ["us-west"],
		sourceDeploymentId: "dep-running",
		trigger: DeploymentTrigger.REDEPLOY,
	});
	expect(sent[0]?.spec).toBeUndefined();
	expect(sent[0]?.commit).toBeUndefined();
});

test("the dashboard row menu identifies its resource, confirms restart with a toast and navigates to scaling", async () => {
	const { api, router } = await setup(
		"dashboard",
		[1280, 900],
		dashboardApi().on(DeploymentService, { createDeployment: () => ({}) }),
	);
	const action = page
		.getByRole("table", { name: "Resources", exact: true })
		.getByRole("button", { name: `Actions for ${longName}`, exact: true });
	await action.click();
	const menu = page.getByRole("menu");
	await expect.element(menu.getByText(longName, { exact: true })).toBeVisible();
	await expect.element(menu.getByRole("separator")).toHaveLength(2);
	await expect.element(menu.getByRole("menuitem")).toHaveLength(6);
	for (const [index, name] of [
		"View logs",
		"View events",
		/Restart\s*1 replica/,
		"Scale",
		"Settings",
		"Delete",
	].entries()) {
		await expect.element(menu.getByRole("menuitem").nth(index)).toMatchTextContent(name);
	}
	await menu.getByRole("menuitem", { name: /^Restart/ }).click();
	const confirm = page.getByRole("dialog", {
		name: `Restart ${longName}`,
		exact: true,
	});
	await expect.element(confirm).toBeVisible();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
	await confirm.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(page.getByText(`Redeploying ${longName}`, { exact: true })).toBeVisible();
	await action.click();
	await menu.getByRole("menuitem", { name: "Scale", exact: true }).click();
	expect(new URLSearchParams(router.state.location.search).get("tab")).toBe("scaling");
	expect(router.state.location.pathname).toMatch(/\/resource\/res-0$/);
});
