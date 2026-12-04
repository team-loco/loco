import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { draftsKey } from "@/lib/drafts";
import { dashboardApi, deployments, desktop, longName, resources, resourcesTable, setup } from "./dashboard-fixture";

test("the dashboard bounds history and bucket queries and shows resource-relative deployment times", async () => {
	const { api } = await setup("dashboard", desktop);
	await expect.element(resourcesTable().getByRole("row").filter({ hasText: longName })).toMatchTextContent(/1h ago$/);
	await expect.element(page.getByText("now", { exact: true })).not.toBeInTheDocument();
	await expect
		.poll(() =>
			api
				.requests(DeploymentService, "queryDeploymentBuckets")
				.some((r) => r.groupByResource && r.resourceIds.length > 0),
		)
		.toBe(true);
	expect(api.requests(DeploymentService, "queryDeploymentBuckets").some((r) => r.bucketCount === 1)).toBe(true);
	expect(
		api
			.requests(ResourceService, "listWorkspaceResources")
			.some((request) => request.environmentScoped && request.pageSize === 10),
	).toBe(true);
	const listed = api.requests(DeploymentService, "listDeployments");
	expect(listed.length).toBeGreaterThan(0);
	for (const request of listed) {
		expect(request.pageSize).toBe(10);
		expect(request.startTime).toBeDefined();
	}
});

test("a saved draft opens from its dashboard row menu", async () => {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{
				id: "draft-1",
				name: "draft-api",
				slug: "draft-api",
				image: "example.invalid/draft:1",
				createdMs: Date.now(),
				edits: {},
			},
		]),
	);
	const { router } = await setup("dashboard", desktop);
	await resourcesTable().getByRole("button", { name: "Actions for draft-api", exact: true }).click();
	await page.getByRole("menuitem", { name: "Open draft", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("draft")).toBe("draft-1");
	await expect.element(page.getByRole("dialog", { name: "draft-api", exact: true })).toBeVisible();
});

test.each([
	{ search: "?env=production", persisted: 2 },
	{ search: "?env=production", persisted: 10 },
	{ search: "?env=production&status=draft", persisted: 0 },
])(
	"dashboard drafts remain reachable in ten-row pages: $search, $persisted persisted",
	async ({ search, persisted }) => {
		localStorage.setItem(
			draftsKey("org-1", "wks-1", "env-1"),
			JSON.stringify(
				Array.from({ length: 11 }, (_, i) => ({
					id: `draft-${String(i)}`,
					name: `draft-api-${String(i)}`,
					slug: `draft-api-${String(i)}`,
					image: "example.invalid/draft:1",
					createdMs: Date.now() - i,
					edits: {},
				})),
			),
		);
		const rows = Array.from({ length: persisted }, (_, i) =>
			create(ResourceSchema, {
				workspaceId: "wks-1",
				id: `res-${String(i)}`,
				name: `persisted-${String(i)}`,
				slug: `persisted-${String(i)}`,
			}),
		);
		const api = dashboardApi().on(ResourceService, {
			listWorkspaceResources: () => ({ resources: rows, totalCount: rows.length }),
		});
		await setup("dashboard", desktop, api, search);
		const section = page.getByRole("region", { name: "Resources", exact: true });
		await expect.element(resourcesTable().getByRole("row")).toHaveLength(11);
		await section.getByRole("button", { name: "Next page", exact: true }).click();
		if (persisted === 10) {
			await expect.element(resourcesTable().getByRole("row")).toHaveLength(11);
			await section.getByRole("button", { name: "Next page", exact: true }).click();
		}
		await expect
			.element(resourcesTable().getByRole("button", { name: "Actions for draft-api-10", exact: true }))
			.toBeVisible();
		await expect.element(section.getByRole("button", { name: "Next page", exact: true })).toBeDisabled();
		await expect.element(section.getByRole("button", { name: "First page", exact: true })).toBeEnabled();
		await section.getByRole("button", { name: "Previous page", exact: true }).click();
		await expect.element(resourcesTable().getByRole("row")).toHaveLength(11);
	},
);

test("clearing a no-match filter restores the dashboard resources", async () => {
	const { router } = await setup("dashboard", desktop, dashboardApi(), "?env=production&q=zzz-none");
	await expect.element(page.getByText("Nothing matches “zzz-none”.", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: "Clear filters", exact: true }).last().click();
	await expect.element(resourcesTable().getByRole("link", { name: longName, exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).has("q")).toBe(false);
});

test("resource-list failure retries the dashboard", async () => {
	let failing = true;
	const api = dashboardApi().on(ResourceService, {
		listWorkspaceResources: () => {
			if (failing) throw new ConnectError("boom", Code.Internal);
			return { resources, totalCount: resources.length };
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
