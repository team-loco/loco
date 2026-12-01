import { create } from "@bufbuild/protobuf";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Dashboard } from "@/pages/Dashboard";
import { Resources } from "@/pages/Resources";

import { FakeApi, renderConsole } from "../fixture";

const longName = "responsive-resource-with-a-deliberately-long-name";
const lastName = "responsive-second-resource";
const resources = [longName, lastName].map((name, i) =>
	create(ResourceSchema, {
		id: `res-${String(i)}`,
		workspaceId: "wks-1",
		slug: name,
		name,
	}),
);

async function setup(list = false) {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({
				scopes: [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
					entityType: EntityType.ORGANIZATION,
					entityId: "org-1",
					scope,
				})),
			}),
		})
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }) })
		.on(WorkspaceService, { getWorkspace: () => ({ workspace: { id: "wks-1", orgId: "org-1", name: "shared" } }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({ historyRetention: { events: { seconds: 604800n } }, systemRetentionDays: 7 }),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => ({
				resources: request.type === ResourceType.CRON ? [] : resources,
				totalCount: request.type === ResourceType.CRON ? 0 : 2,
			}),
			getEnvironmentAllocation: () => ({}),
			listRegions: () => ({ regions: [] }),
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [] }),
			queryDeploymentBuckets: () => ({ buckets: [] }),
		})
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(ObservabilityService, { queryMetrics: () => ({ series: [] }) });
	return await renderConsole(list ? <Resources /> : <Dashboard />, {
		api,
		route: `/org/org-1/wks/wks-1${list ? "/resources" : ""}?env=production`,
		path: "/org/:orgId/wks/:workspaceId/*",
	});
}

test("at 390px a mouse wheel reaches the last row actions and opens that resource activity", async () => {
	const { router } = await setup();
	const table = page.getByRole("table", { name: "Resources", exact: true });
	const action = table.getByRole("button", { name: /^Actions for / }).last();
	await expect.element(action).toHaveAccessibleName(`Actions for ${lastName}`);
	const scroller = table.element().parentElement;
	if (scroller === null) throw new Error("The resource table has no scroll container");
	await userEvent.wheel(table, { delta: { x: 2000, y: 0 } });
	await expect.poll(() => scroller.scrollLeft).toBeGreaterThan(0);
	await expect.poll(() => scroller.scrollLeft >= scroller.scrollWidth - scroller.clientWidth - 1).toBe(true);
	await action.click();
	const menu = page.getByRole("menu");
	await expect.element(menu.getByText(lastName, { exact: true })).toBeVisible();
	await menu.getByRole("menuitem", { name: "View events", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: `${lastName} activity`, exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("activity")).toBe(lastName);
});

test("at 390px a resource name reveals its full text in a tooltip", async () => {
	await setup(true);
	await page.getByRole("table").getByText(longName, { exact: true }).first().hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(longName);
	const tooltip = document.querySelector('[data-slot="tooltip-content"]');
	if (tooltip === null) throw new Error("The resource name tooltip did not open");
	await expect.element(page.elementLocator(tooltip)).toBeVisible();
});
