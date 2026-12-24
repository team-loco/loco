import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { draftsKey } from "@/lib/drafts";
import {
	dashboardApi,
	deployments,
	desktop,
	lastName,
	longName,
	resources,
	resourcesTable,
	setup,
} from "./dashboard-fixture";

test("the dashboard bounds its deployment history queries", async () => {
	const { api } = await setup("dashboard", desktop);
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).toBeVisible();
	await expect
		.poll(() =>
			api
				.requests(DeploymentService, "queryDeploymentBuckets")
				.some((r) => r.groupByResource && r.resourceIds.length > 0),
		)
		.toBe(true);
	expect(api.requests(DeploymentService, "queryDeploymentBuckets").some((r) => r.bucketCount === 49)).toBe(true);
	const listed = api.requests(DeploymentService, "listDeployments");
	expect(listed.length).toBeGreaterThan(0);
	for (const request of listed) {
		expect(request.pageSize).toBe(200);
		expect(request.startTime).toBeDefined();
	}
});

test.each(["dashboard", "resources"] as const)(
	"the %s table shows its main columns without scrolling",
	async (view) => {
		await setup(view, desktop);
		const table = resourcesTable();
		for (const name of ["Status", "Version", "Region", "Traffic, last hour", "Deployed"])
			await expect.element(table.getByRole("columnheader", { name, exact: true })).toBeVisible();
		await expect.element(table.getByRole("row").filter({ hasText: longName })).toMatchTextContent(/1h ago/);
		const scroller = table.element().parentElement!;
		expect(scroller.scrollWidth).toBeLessThanOrEqual(scroller.clientWidth);
	},
);

test("View all opens the resources page with the table's search, filters and sort only", async () => {
	const { router } = await setup(
		"dashboard",
		desktop,
		dashboardApi(),
		"?env=production&q=responsive&status=healthy&sort=created.desc&size=50&unrelated=1",
	);
	await page
		.getByRole("region", { name: "Resources", exact: true })
		.getByRole("link", { name: "View all", exact: true })
		.click();
	await expect.poll(() => router.state.location.pathname).toMatch(/\/resources$/);
	const params = new URLSearchParams(router.state.location.search);
	expect(Object.fromEntries(params)).toEqual({
		env: "production",
		q: "responsive",
		status: "healthy",
		sort: "created.desc",
	});
});

test.each(["dashboard", "resources"] as const)(
	"the %s replicas column totals ready and desired replicas across regions",
	async (view) => {
		const twoRegions = create(ResourceSchema, {
			id: "res-0",
			workspaceId: "wks-1",
			slug: longName,
			name: longName,
			type: ResourceType.SERVICE,
			environmentStatuses: [
				{
					environmentId: "env-1",
					status: ResourceStatus.HEALTHY,
					regions: [
						{ region: "us-ca-1", desiredReplicas: 2, readyReplicas: 2 },
						{ region: "us-va-1", desiredReplicas: 2, readyReplicas: 1 },
					],
				},
			],
		});
		const api = dashboardApi().on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [twoRegions], totalCount: 1 }),
		});
		await setup(view, desktop, api, "?env=production&cols=status,replicas");
		const row = resourcesTable().getByRole("row").filter({ hasText: longName });
		await expect.element(row).toBeVisible();
		await expect.element(row).toMatchTextContent("3/4");
	},
);

test("deployed shows the newest deployment when regions run different ones", async () => {
	const deployment = (id: string, region: string, tag: string, ageMs: number) =>
		create(DeploymentSchema, {
			id,
			resourceId: "res-0",
			environmentId: "env-1",
			status: DeploymentStatus.RUNNING,
			createdAt: timestampFromMs(Date.now() - ageMs),
			startedAt: timestampFromMs(Date.now() - ageMs),
			placements: [{ region, live: true, status: PlacementStatus.RUNNING }],
			spec: {
				spec: {
					case: "service",
					value: {
						build: { type: "image", image: `registry.example.com/responsive/application:${tag}` },
						port: 8080,
						regions: { [region]: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
					},
				},
			},
		});
	const older = deployment("dep-old", "us-ca-1", "v1", 7_200_000);
	const newer = deployment("dep-new", "us-va-1", "v2", 3_600_000);
	const twoRegions = create(ResourceSchema, {
		id: "res-0",
		workspaceId: "wks-1",
		slug: longName,
		name: longName,
		type: ResourceType.SERVICE,
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: older.id,
						servingDeploymentId: older.id,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
					{
						region: "us-va-1",
						deploymentId: newer.id,
						servingDeploymentId: newer.id,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	});
	const api = dashboardApi()
		.on(ResourceService, { listWorkspaceResources: () => ({ resources: [twoRegions], totalCount: 1 }) })
		.on(DeploymentService, {
			getDeployment: (request) => ({ deployment: [older, newer].find((d) => d.id === request.deploymentId) }),
		});
	await setup("dashboard", desktop, api);
	const row = resourcesTable().getByRole("row").filter({ hasText: longName });
	await expect.element(row).toMatchTextContent(/1h ago/);
});

test("a region only a draft uses is a choice in the region filter", async () => {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{
				id: "draft-1",
				name: "draft-api",
				slug: "draft-api",
				type: "service",
				image: "example.invalid/draft:1",
				createdMs: Date.now(),
				edits: { regions: ["us-draft-1"] },
			},
		]),
	);
	await setup("dashboard", desktop);
	await page.getByRole("button", { name: "Region: All regions", exact: true }).click();
	await expect.element(page.getByRole("menuitemradio", { name: /^us-draft-1\b/ })).toBeVisible();
});

test("the status, version and replicas columns follow the selected environment", async () => {
	const staged = create(ResourceSchema, {
		id: "res-0",
		workspaceId: "wks-1",
		slug: longName,
		name: longName,
		type: ResourceType.SERVICE,
		environmentStatuses: [
			{
				environmentId: "env-1",
				status: ResourceStatus.HEALTHY,
				regions: [{ region: "us-ca-1", desiredReplicas: 1, readyReplicas: 1 }],
			},
			{
				environmentId: "env-2",
				status: ResourceStatus.DEGRADED,
				regions: [{ region: "us-ca-1", desiredReplicas: 3, readyReplicas: 1 }],
			},
		],
	});
	const api = dashboardApi()
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
					{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
				],
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [staged], totalCount: 1 }),
		});
	await setup("dashboard", desktop, api, "?env=staging&cols=status,version,replicas");
	const table = resourcesTable();
	for (const name of ["Status", "Version", "Replicas"])
		await expect.element(table.getByRole("columnheader", { name, exact: true })).toBeVisible();
	const row = table.getByRole("row").filter({ hasText: longName });
	await expect.element(row).toMatchTextContent("Degraded");
	await expect.element(row).toMatchTextContent("1/3");
});

test("a saved draft opens from its dashboard row menu", async () => {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{
				id: "draft-1",
				name: "draft-api",
				slug: "draft-api",
				type: "service",
				image: "example.invalid/draft:1",
				createdMs: Date.now(),
				edits: {},
			},
		]),
	);
	const { router } = await setup("dashboard", desktop);
	await resourcesTable().getByRole("button", { name: "Actions for draft-api", exact: true }).click();
	await page.getByRole("menuitem", { name: "Edit draft", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe("draft-1");
	await expect.element(page.getByRole("dialog", { name: "draft-api", exact: true })).toBeVisible();
});

test("clearing a no-match filter restores the dashboard resources", async () => {
	const { router } = await setup("dashboard", desktop, dashboardApi(), "?env=production&q=zzz-none");
	await expect.element(page.getByText("zzz-none", { exact: false })).toBeVisible();
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Clear filters", exact: true }).last().click();
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).toBeVisible();
	await expect.element(resourcesTable().getByRole("link", { name: lastName, exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).has("q")).toBe(false);
});

test("resource-list failure retries the dashboard", async () => {
	let failing = true;
	const api = dashboardApi().on(WorkspaceService, {
		getWorkspace: () => {
			if (failing) throw new ConnectError("boom", Code.Internal);
			return {
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					resourceCount: resources.length,
				},
			};
		},
	});
	await setup("dashboard", desktop, api);
	const alert = page.getByRole("alert");
	await expect.element(alert.getByRole("heading")).toHaveTextContent("Couldn’t load the dashboard");
	failing = false;
	await alert.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).toBeVisible();
});

test("deployment-card failure copies its scope and retries without losing resources", async () => {
	let failing = true;
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => {
			if (failing) throw new ConnectError("boom", Code.Internal);
			return { deployments };
		},
	});
	const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		await setup("dashboard", desktop, api);
		const card = page.getByRole("region", { name: "Deployments", exact: true });
		const alert = card.getByRole("alert");
		await expect.element(alert.getByRole("heading")).toHaveTextContent("Couldn’t load deployments");
		await alert.getByRole("button", { name: "Copy details", exact: true }).click();
		expect(write).toHaveBeenCalledWith(expect.stringContaining("Org: acme  Workspace: shared  Env: production"));
		failing = false;
		await alert.getByRole("button", { name: "Retry", exact: true }).click();
		await expect.element(card.getByRole("table", { name: "Deployments", exact: true })).toBeVisible();
		await expect.element(resourcesTable()).toBeVisible();
	} finally {
		write.mockRestore();
	}
});

test("an empty environment omits its label and keeps the creation environment and documentation link", async () => {
	const api = dashboardApi()
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{
						id: "env-stage",
						workspaceId: "wks-1",
						slug: "staging",
						name: "Staging",
					},
				],
			}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					resourceCount: 0,
				},
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [], totalCount: 0 }),
		});
	const { router } = await setup("dashboard", desktop, api, "?env=staging");
	await expect.element(page.getByRole("heading", { name: "No resources", exact: true })).toBeVisible();
	const section = page.getByRole("heading", { name: "No resources", exact: true }).element().closest("section");
	if (section === null) throw new Error("Empty state has no section");
	await expect.element(page.elementLocator(section).getByText("Staging", { exact: true })).not.toBeInTheDocument();
	await expect
		.element(page.getByRole("link", { name: "Read the docs", exact: true }))
		.toHaveAttribute("target", "_blank");
	const createLink = page.getByRole("link", { name: "New resource", exact: true }).element();
	expect(new URL(createLink.getAttribute("href") ?? "", location.origin).searchParams.get("env")).toBe("staging");
	expect(new URLSearchParams(router.state.location.search).get("env")).toBe("staging");
});

test("the resource total comes from the workspace's resource count, not a counting list request", async () => {
	const api = dashboardApi()
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: "wks-1",
					orgId: "org-1",
					name: "shared",
					resourceCount: 120,
				},
			}),
		})
		.on(OrgService, {
			getOrgLimits: () => ({
				limits: { limits: { resourcesPerWorkspace: 120 } },
			}),
		});
	await setup("resources", desktop, api);
	await expect.element(page.getByRole("link", { name: /Workspace limit reached/ })).toBeVisible();
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).toBeVisible();
	expect(api.requests(WorkspaceService, "getWorkspace").length).toBeGreaterThan(0);
});

test("a caller whose grants are in another workspace sees no resources, not an error", async () => {
	const api = dashboardApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: [{ entityType: EntityType.RESOURCE, entityId: "res-elsewhere", scope: Scope.READ }],
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => {
				throw new ConnectError("permission denied", Code.PermissionDenied);
			},
		});
	await setup("dashboard", desktop, api);
	await expect
		.element(page.getByText("You have access to 0 resources in this workspace", { exact: true }))
		.toBeVisible();
});
