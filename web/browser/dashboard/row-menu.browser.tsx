import { historyFixture } from "../deployments/history-fixture";
import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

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
	ResourceService,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { DashboardRowMenu } from "@/pages/dashboard/DashboardRowMenu";
import { envResource } from "@/pages/dashboard/useDashboardData";

import { FakeApi, renderApp } from "../fixture";

import { dashboardApi, desktop, longName, resourcesTable, setup } from "./dashboard-fixture";

const environmentId = "env-production";
const workspaceId = "wks-1";

const running = create(DeploymentSchema, {
	id: "dep-running",
	resourceId: "res-svc-1",
	environmentId,
	createdAt: timestampFromDate(new Date("2026-11-01T10:00:00Z")),
	placements: [create(DeploymentPlacementSchema, { region: "us-west", live: true, status: PlacementStatus.RUNNING })],
});

const failed = create(DeploymentSchema, {
	id: "dep-failed",
	resourceId: "res-svc-1",
	environmentId,
	createdAt: timestampFromDate(new Date("2026-11-02T10:00:00Z")),
	placements: [create(DeploymentPlacementSchema, { region: "us-west", live: false, status: PlacementStatus.FAILED })],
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
	await expect.element(restart).not.toHaveAttribute("aria-disabled", "true");
	await restart.click();
	return page.getByRole("dialog", { name: "Restart svc-1" });
}

test("a cancelled restart sends nothing and reopening it at once restarts once", async () => {
	const api = new FakeApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: [{ scope: Scope.WRITE, entityType: EntityType.WORKSPACE, entityId: workspaceId }],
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
		desktop,
		dashboardApi().on(DeploymentService, { createDeployment: () => ({}) }),
	);
	const action = resourcesTable().getByRole("button", { name: `Actions for ${longName}`, exact: true });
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

test("the dashboard offers its last good rollout and expands the rollback spec comparison", async () => {
	const fixture = historyFixture();
	await setup("dashboard", desktop, fixture.api);
	await expect.element(page.getByRole("group", { name: /^Allocated: / })).toBeVisible();
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	await expect
		.element(page.getByRole("menuitem", { name: /^Restart\s*1 replica$/ }))
		.not.toHaveAttribute("aria-disabled", "true");
	const rollback = page.getByRole("menuitem", { name: /^Roll back\s*to / });
	await expect.element(rollback).not.toHaveAttribute("aria-disabled", "true");
	await rollback.click();
	const dialog = page.getByRole("dialog", {
		name: "Roll back history-pilot",
		exact: true,
	});
	await expect.element(dialog.getByText(/^(\d+ changes?, \d+ unchanged|No spec changes, \d+ settings)$/)).toBeVisible();
	await dialog.getByRole("button", { name: "Show everything", exact: true }).click();
	await expect.element(dialog.getByRole("rowheader", { name: "image", exact: true })).toBeVisible();
	await expect.element(dialog.getByRole("button", { name: /^Only changes/ })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a region selection stays checked and deleting a running resource requires its typed name", async () => {
	const fixture = historyFixture();
	fixture.resource.environmentStatuses[0]!.regions.push(
		create(RegionStatusSchema, {
			region: "us-va-1",
			deploymentId: fixture.deployments[0]!.id,
			status: ResourceStatus.HEALTHY,
			desiredReplicas: 1,
			readyReplicas: 1,
		}),
	);
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({
			resources: [fixture.resource],
			totalCount: 1,
			facets: {
				regions: [
					{ region: "us-ca-1", count: 1 },
					{ region: "us-va-1", count: 1 },
				],
			},
		}),
	});
	await setup("resources", desktop, fixture.api);
	await page.getByRole("button", { name: "Region: All regions", exact: true }).click();
	const region = page.getByRole("menuitemradio", { name: /^us-va-1/ });
	await region.click();
	await expect.element(region).toHaveAttribute("aria-checked", "true");
	expect(region.element().querySelector("svg")).not.toBeNull();
	await userEvent.keyboard("{Escape}");
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const dialog = page.getByRole("alertdialog", {
		name: "Delete history-pilot?",
		exact: true,
	});
	await expect
		.element(
			dialog.getByText("It is running. Deleting it stops its compute", {
				exact: false,
			}),
		)
		.toBeVisible();
	await expect.element(dialog.getByRole("button", { name: "Delete", exact: true })).toBeDisabled();
	await dialog.getByRole("textbox").fill("history-pilot");
	await expect.element(dialog.getByRole("button", { name: "Delete", exact: true })).toBeEnabled();
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	expect(fixture.api.requests(ResourceService, "deleteResource")).toHaveLength(0);
});

test("a writer sees why deleting a resource from its row needs admin access", async () => {
	const fixture = historyFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ scope: Scope.WRITE, entityType: EntityType.ORGANIZATION, entityId: "org-1" }] }),
	});
	await setup("resources", desktop, fixture.api);
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	const remove = page.getByRole("menuitem", { name: "Delete", exact: true });
	await expect.element(remove).toBeDisabled();
	await expect.element(remove).toHaveAttribute("title", "Needs admin access to this resource");
});
