import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { AuditRecordSchema, AuditService } from "@gen/loco/audit/v1/audit_pb";
import { expect, onTestFinished, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Audit } from "@/pages/Audit";
import { Resource } from "@/pages/Resource";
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
		type: ResourceType.SERVICE,
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: `dep-${String(i)}`,
						servingDeploymentId: `dep-${String(i)}`,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	}),
);

const deployments = resources.map((resource, i) =>
	create(DeploymentSchema, {
		id: `dep-${String(i)}`,
		resourceId: resource.id,
		environmentId: "env-1",
		status: DeploymentStatus.RUNNING,
		createdAt: timestampFromMs(Date.now() - 3_600_000),
		placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
		spec: {
			spec: {
				case: "service",
				value: {
					build: { type: "image", image: "registry.example.com/responsive/application:production" },
					port: 8080,
					observability: { injectOtel: true },
					regions: { "us-ca-1": { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
				},
			},
		},
	}),
);
const records = resources.map((resource, i) =>
	create(AuditRecordSchema, {
		id: `audit-record-${String(i)}`,
		seq: BigInt(i + 1),
		action: "deployment.requested",
		outcome: "succeeded",
		orgId: "org-1",
		workspaceId: "wks-1",
		resourceId: resource.id,
		environmentId: "env-1",
		target: { type: "resource", id: resource.id, name: resource.name },
		principal: { type: "user", id: "user-1", name: "Application operator", email: "operator@acme.example.test" },
		occurredAt: timestampFromMs(Date.now() - 60_000),
	}),
);
const base = "/org/org-1/wks/wks-1";
const views = {
	dashboard: { ui: <Dashboard />, route: base, path: "/org/:orgId/wks/:workspaceId", table: "Resources" },
	resources: {
		ui: <Resources />,
		route: `${base}/resources`,
		path: "/org/:orgId/wks/:workspaceId/resources",
		table: "Resources",
	},
	resource: {
		ui: <Resource />,
		route: `${base}/resource/res-0`,
		path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		table: "Deployments",
	},
	audit: { ui: <Audit />, route: "/org/org-1/audit", path: "/org/:orgId/audit", table: "Audit events" },
};

async function setup(view: keyof typeof views = "dashboard", viewport: readonly [number, number] = [390, 844]) {
	await page.viewport(viewport[0], viewport[1]);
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
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "acme" }] }),
			listOrgMembers: () => ({ members: [] }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
			listOrgWorkspaces: () => ({ workspaces: [{ id: "wks-1", orgId: "org-1", name: "shared" }] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				historyRetention: { events: { seconds: 604800n } },
				systemRetentionDays: 7,
				serviceDefaults: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => ({
				resources: request.type === ResourceType.CRON ? [] : resources,
				totalCount: request.type === ResourceType.CRON ? 0 : 2,
			}),
			getResource: (request) => ({ resource: resources.find((resource) => resource.id === request.key.value) }),
			getEnvironmentAllocation: () => ({}),
			listRegions: () => ({ regions: [] }),
		})
		.on(DeploymentService, {
			listDeployments: (request) => ({
				deployments: deployments.filter(
					(deployment) => request.resourceId === "" || deployment.resourceId === request.resourceId,
				),
			}),
			getDeployment: (request) => ({
				deployment: deployments.find((deployment) => deployment.id === request.deploymentId),
			}),
			queryDeploymentBuckets: () => ({ buckets: [] }),
		})
		.on(EventService, { listEvents: () => ({ events: [] }), async *streamEvents() {} })
		.on(ObservabilityService, { queryMetrics: () => ({ series: [] }), queryRequestMetrics: () => ({ buckets: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(AuditService, { listAudit: () => ({ records, totalCount: records.length }) });
	const target = views[view];
	const route = view === "audit" ? target.route : `${target.route}?env=production`;
	return await renderConsole(target.ui, { api, route, path: target.path });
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
	await setup("resources");
	await page.getByRole("table").getByText(longName, { exact: true }).first().hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(longName);
	const tooltip = document.querySelector('[data-slot="tooltip-content"]');
	if (tooltip === null) throw new Error("The resource name tooltip did not open");
	await expect.element(page.elementLocator(tooltip)).toBeVisible();
});

test("pages stay within the viewport and overflowing tables reveal their last header at phone and zoom widths", async () => {
	for (const viewport of [
		[360, 800],
		[390, 844],
		[853, 533],
	] as const) {
		for (const view of ["dashboard", "resources", "resource", "audit"] as const) {
			const rendered = await setup(view, viewport);
			const context = `${view} at ${String(viewport[0])}×${String(viewport[1])}`;
			try {
				await expect.element(page.getByRole("table", { name: views[view].table, exact: true })).toBeVisible();
				await expect
					.poll(() => document.documentElement.scrollWidth, { message: `${context}: page scrolls sideways` })
					.toBeLessThanOrEqual(window.innerWidth);
				const scrollers = [...document.querySelectorAll<HTMLElement>('[data-slot="data-table"]')].filter(
					(container) => container.scrollWidth > container.clientWidth + 1,
				);
				expect(scrollers.length, `${context}: fixture must overflow a table`).toBeGreaterThan(0);
				for (const container of scrollers) {
					const lastHeader = container.querySelector<HTMLElement>("thead th:last-child");
					if (lastHeader === null) throw new Error(`${context}: table has no last header`);
					await userEvent.wheel(page.elementLocator(container), { delta: { x: container.scrollWidth, y: 0 } });
					await expect
						.poll(() => container.scrollLeft, { message: `${context}: wheel must scroll the table` })
						.toBeGreaterThan(0);
					await expect.poll(() => container.scrollLeft >= container.scrollWidth - container.clientWidth - 1).toBe(true);
					await expect
						.poll(
							() => {
								const header = lastHeader.getBoundingClientRect();
								const bounds = container.getBoundingClientRect();
								const startsInside = header.left >= bounds.left - 1;
								const endsInside = header.right <= bounds.right + 1;
								return startsInside && endsInside;
							},
							{ message: `${context}: last table header must be fully reachable` },
						)
						.toBe(true);
				}
			} finally {
				await rendered.unmount();
				rendered.queryClient.clear();
				localStorage.clear();
			}
		}
	}
});
