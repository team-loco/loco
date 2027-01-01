import { historyFixture } from "../deployments/history-fixture";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { DeploymentService, DeploymentTrigger } from "@gen/loco/deployment/v1/deployment_pb";
import {
	RegionStatusSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";

import { dashboardApi, desktop, longName, resourcesTable, setup } from "./dashboard-fixture";

const resourceRestart = {
	resourceId: "res-0",
	environmentId: "env-1",
	regions: ["us-ca-1"],
	sourceDeploymentId: "dep-0",
	trigger: DeploymentTrigger.REDEPLOY,
};

async function chooseRestart() {
	await resourcesTable()
		.getByRole("button", { name: `Actions for ${longName}`, exact: true })
		.click();
	const restart = page.getByRole("menuitem", { name: /^Restart/ });
	await expect.element(restart).not.toHaveAttribute("aria-disabled", "true");
	await restart.click();
	return page.getByRole("dialog", { name: `Restart ${longName}`, exact: true });
}

test("a cancelled restart sends nothing and reopening it at once restarts once", async () => {
	const { api } = await setup("resources", desktop);

	const first = await chooseRestart();
	await expect.element(first).toBeVisible();
	await first.getByRole("button", { name: "Cancel" }).click();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);

	const second = await chooseRestart();
	await second.getByRole("button", { name: "Restart", exact: true }).click();
	await expect.element(second).not.toBeInTheDocument();

	const sent = api.requests(DeploymentService, "createDeployment");
	expect(sent).toHaveLength(1);
	expect(sent[0]).toMatchObject(resourceRestart);
	expect(sent[0]?.spec).toBeUndefined();
	expect(sent[0]?.commit).toBeUndefined();
});

test("a service row menu confirms restart with a toast and navigates to scaling", async () => {
	const { api, router } = await setup(
		"resources",
		desktop,
		dashboardApi().on(DeploymentService, { createDeployment: () => ({}) }),
	);
	const action = resourcesTable().getByRole("button", { name: `Actions for ${longName}`, exact: true });
	await action.click();
	const menu = page.getByRole("menu");
	for (const name of ["View logs", "View events", /Restart\s*1 replica/, "Scale", "Settings", "Delete"])
		await expect.element(menu.getByRole("menuitem", { name })).toBeVisible();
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

test("a row menu offers its last good rollout and expands the rollback spec comparison", async () => {
	const fixture = historyFixture();
	await setup("resources", desktop, fixture.api);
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

test("a rollback confirmed again after a failure resends its key, and a new rollback picks another", async () => {
	const fixture = historyFixture();
	let attempts = 0;
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			attempts += 1;
			if (attempts === 1) throw new ConnectError("network error", Code.Unavailable);
			return { deploymentId: "dep-new" };
		},
	});
	await setup("resources", desktop, fixture.api);
	const rollBack = async () => {
		await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
		await page.getByRole("menuitem", { name: /^Roll back\s*to / }).click();
		const dialog = page.getByRole("dialog", { name: "Roll back history-pilot", exact: true });
		await dialog.getByRole("button", { name: "Roll back", exact: true }).click();
		return dialog;
	};
	const dialog = await rollBack();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await dialog.getByRole("button", { name: "Roll back", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	await rollBack();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(3);
	const [failed, retried, next] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(failed?.idempotencyKey).not.toBe("");
	expect(retried?.idempotencyKey).toBe(failed?.idempotencyKey);
	expect(next?.idempotencyKey).not.toBe(failed?.idempotencyKey);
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
		listWorkspaceResources: (request) => ({
			resources: [ResourceType.UNSPECIFIED, fixture.resource.type].includes(request.type) ? [fixture.resource] : [],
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

test("deleting a service with a volume says what stays", async () => {
	const fixture = historyFixture();
	fixture.resource.environments[0]!.run = create(RunSettingsSchema, {
		volume: { volumeId: "res-vol", path: "/data" },
	});
	fixture.api.on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: [ResourceType.UNSPECIFIED, fixture.resource.type].includes(request.type) ? [fixture.resource] : [],
			totalCount: 1,
		}),
	});
	await setup("resources", desktop, fixture.api);
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete", exact: true }).click();
	const kept = "Its volume and files stay, and so do the environment's secrets.";
	await expect.element(page.getByRole("alertdialog").getByText(kept, { exact: false })).toBeVisible();
});

test("a writer sees why deleting a resource from its row needs admin access", async () => {
	const fixture = historyFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({
			scopes: [Scope.READ, Scope.WRITE].map((scope) => ({
				scope,
				entityType: EntityType.ORGANIZATION,
				entityId: "org-1",
			})),
		}),
	});
	await setup("resources", desktop, fixture.api);
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	const remove = page.getByRole("menuitem", { name: "Delete", exact: true });
	await expect.element(remove).toBeDisabled();
	await expect.element(remove).toHaveAttribute("title", "Needs admin access to this resource");
});

test("a restart confirmed again after a lost reply resends its request", async () => {
	const fixture = historyFixture();
	fixture.api
		.on(DeploymentService, { createDeployment: () => ({ deploymentId: "dep-new" }) })
		.loseReplies(DeploymentService, "createDeployment");
	await setup("resources", desktop, fixture.api);
	await page.getByRole("button", { name: "Actions for history-pilot", exact: true }).click();
	await page.getByRole("menuitem", { name: /^Restart/ }).click();
	const dialog = page.getByRole("dialog", { name: "Restart history-pilot", exact: true });
	const confirm = dialog.getByRole("button", { name: "Restart", exact: true });
	await confirm.click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	await confirm.click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [lost, retried] = fixture.api.requests(DeploymentService, "createDeployment");
	expect(lost?.idempotencyKey).not.toBe("");
	expect(retried).toEqual(lost);
});
