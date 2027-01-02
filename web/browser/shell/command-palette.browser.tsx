import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DeploymentSchema, DeploymentService, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Resource } from "@/pages/Resource";

import { FakeApi, renderConsole } from "../fixture";

const orgId = "org-acme-12345678";
const workspaceId = "wks-shared";
const environmentId = "env-production";
const base = `/org/${orgId}/wks/${workspaceId}`;
const catalogId = "res-catalog";
const deployment = create(DeploymentSchema, {
	id: "dep-catalog",
	resourceId: catalogId,
	environmentId,
	createdAt: timestampFromMs(Date.now() - 3_600_000),
	placements: [{ region: "us-ca-1", live: true, status: PlacementStatus.RUNNING }],
	spec: {
		spec: {
			case: "service",
			value: {
				build: { type: "image", image: "example.invalid/app:1" },
				port: 8080,
				observability: { injectOtel: true, traceSampling: 100 },
				regions: { "us-ca-1": { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
			},
		},
	},
});
const resources = ["product-catalog", "api", ...Array.from({ length: 6 }, (_, i) => `bulk-${String(i + 1)}`)].map(
	(name, i) =>
		create(ResourceSchema, {
			id: i === 0 ? catalogId : `res-${String(i)}`,
			workspaceId,
			name,
			slug: name,
			environmentStatuses: [
				{
					environmentId,
					status: ResourceStatus.HEALTHY,
					regions: [
						{
							region: "us-ca-1",
							deploymentId: deployment.id,
							servingDeploymentId: deployment.id,
							desiredReplicas: 1,
							readyReplicas: 1,
						},
					],
				},
			],
		}),
);

async function openPalette() {
	await page.getByRole("button", { name: "Search and run commands" }).click();
	return page.getByRole("combobox", { name: "Search resources, pages and actions" });
}
const palette = () => page.getByRole("dialog", { name: "Command palette" });
const results = () => palette().getByRole("listbox", { name: "Results" });

const orgScopes = [Scope.READ, Scope.WRITE, Scope.ADMIN].map((scope) => ({
	entityType: EntityType.ORGANIZATION,
	entityId: orgId,
	scope,
}));

async function setup(
	route = `${base}/resources?env=production`,
	listed: typeof resources = resources,
	scopes: typeof orgScopes = orgScopes,
) {
	const api = new FakeApi()
		.on(UserService, { whoAmI: () => ({ user: { id: "user-owner", name: "Owner" } }) })
		.on(TokenService, {
			getScopes: () => ({ scopes }),
		})
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: orgId, name: "acme" }] }),
			getOrg: () => ({ organization: { id: orgId, name: "acme" } }),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: workspaceId, orgId, name: "shared" } }),
			listOrgWorkspaces: () => ({ workspaces: [] }),
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: environmentId, workspaceId, name: "production", slug: "production" }],
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({
				serviceDefaults: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 },
				systemRetentionDays: 7,
				historyRetention: { events: { seconds: 604800n } },
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: (request) => {
				const matching = listed.filter((r) => r.name.includes(request.query) || r.slug.includes(request.query));
				const pageSize = request.pageSize === 0 ? 50 : request.pageSize;
				return {
					resources: matching.slice(0, pageSize),
					nextPageToken: matching.length > pageSize ? "more" : "",
				};
			},
			getResource: () => ({ resource: resources[0] }),
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [deployment] }),
			getDeployment: () => ({ deployment }),
		})
		.on(EventService, { listEvents: () => ({ events: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) });
	return await renderConsole(
		<Routes>
			<Route path="resources" element={<h1>Resources</h1>} />
			<Route path="resource/:resourceId" element={<Resource />} />
			<Route path="observability" element={<h1>Observability</h1>} />
		</Routes>,
		{ api, route, path: "/org/:orgId/wks/:workspaceId/*" },
	);
}

test("pages rank before six resource matches, word prefixes match and missing commands explain how to search", async () => {
	await setup();
	const query = await openPalette();
	await query.fill("bulk");
	await expect
		.element(results().getByRole("group", { name: "Resources", exact: true }).getByRole("option"))
		.toHaveLength(6);
	await query.fill("log");
	await expect.element(results().getByRole("option").first()).toHaveAccessibleName(/^Logs/);
	await expect.element(results().getByRole("group").first()).toHaveAccessibleName("Go to");
	await expect.element(results().getByRole("option", { name: "product-catalog", exact: true })).not.toBeInTheDocument();
	await query.fill("cat");
	await expect.element(results().getByRole("option", { name: "product-catalog", exact: true })).toBeVisible();
	await query.fill("no such command");
	await expect.element(palette().getByText("Nothing matches.", { exact: true })).toBeVisible();
	await expect.element(palette().getByText(/^Try a page, resource or action/)).toBeVisible();
});

test("copy commands close the palette, write IDs and show the copied organization", async () => {
	await setup();
	const write = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	try {
		for (const [label, id] of [
			["acme organization", orgId],
			["shared workspace", workspaceId],
			["production environment", environmentId],
			["product-catalog resource", catalogId],
		] as const) {
			const query = await openPalette();
			if (id === catalogId) await query.fill("catalog id");
			const option = results().getByRole("option", { name: new RegExp(`^Copy ${label} ID`) });
			await expect.element(option).toMatchTextContent(id.slice(-8));
			await option.click();
			await expect.element(palette()).not.toBeInTheDocument();
			expect(write).toHaveBeenLastCalledWith(id);
			await expect.element(page.getByText(`Copied ${label} ID`, { exact: true })).toBeVisible();
			await expect.element(page.getByText(id, { exact: true })).toBeVisible();
		}
	} finally {
		write.mockRestore();
	}
});

test("resource commands keep focus, go back with Backspace or Escape and open the real resource restart dialog", async () => {
	const { router, api } = await setup();
	const query = await openPalette();
	const chooseCatalog = async () => {
		await query.fill("cat");
		await results().getByRole("option", { name: "product-catalog", exact: true }).click();
	};
	await chooseCatalog();
	await expect
		.element(palette().getByRole("combobox", { name: "What do you want to do with product-catalog?" }))
		.toHaveFocus();
	await expect
		.element(palette().getByRole("button", { name: "Back to all commands" }))
		.toHaveTextContent("product-catalog");
	const group = () => results().getByRole("group", { name: "Resource", exact: true });
	for (const name of ["Open product-catalog", "Logs", "Metrics", "Traces", "Settings"])
		await expect.element(group().getByRole("option", { name, exact: true })).toBeVisible();
	await expect.element(group().getByRole("option", { name: /^Copy resource ID/ })).toBeVisible();
	for (const key of ["{Backspace}", "{Escape}"]) {
		await userEvent.keyboard(key);
		await expect.element(query).toHaveFocus();
		await expect.element(query).toHaveValue("");
		await chooseCatalog();
	}
	await group().getByRole("option", { name: "Open product-catalog", exact: true }).click();
	await expect.element(palette()).not.toBeInTheDocument();
	expect(router.state.location.pathname).toBe(`${base}/resource/${catalogId}`);
	await expect.element(page.getByRole("heading", { name: "product-catalog", exact: true })).toBeVisible();
	await openPalette();
	const thisPage = results().getByRole("group", { name: "This page" });
	for (const name of ["Restart product-catalog", "Logs for product-catalog", "View spec", "Open events", "Settings"])
		await expect.element(thisPage.getByRole("option", { name: new RegExp(`^${name}`) })).toBeVisible();
	await expect
		.element(results().getByRole("group", { name: "Copy" }).getByRole("option").first())
		.toHaveAccessibleName(/^Copy product-catalog resource ID/);
	await thisPage.getByRole("option", { name: "Restart product-catalog", exact: true }).click();
	await expect.element(palette()).not.toBeInTheDocument();
	const restart = page.getByRole("dialog", { name: "Restart product-catalog", exact: true });
	await expect.element(restart).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(restart).not.toBeInTheDocument();
	expect(api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("keyboard selection opens workspace Logs without a resource filter", async () => {
	const { router } = await setup(`${base}/resource/${catalogId}?env=production`);
	await expect.element(page.getByRole("heading", { name: "product-catalog", exact: true })).toBeVisible();
	const query = await openPalette();
	await query.fill("logs");
	const logs = results().getByRole("group", { name: "Go to" }).getByRole("option", { name: "Logs", exact: true });
	await expect.element(logs).toBeVisible();
	const resourceLogs = results()
		.getByRole("group", { name: "This page" })
		.getByRole("option", { name: "Logs for product-catalog", exact: true });
	await expect.element(resourceLogs).toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(logs).toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{Enter}");
	await expect.element(palette()).not.toBeInTheDocument();
	expect(router.state.location.pathname).toBe(`${base}/observability`);
	const params = new URLSearchParams(router.state.location.search);
	expect(params.get("view")).toBe("logs");
	expect(params.has("r")).toBe(false);
});

test("resources stay out of the default commands and Go to resource opens a searchable nested list", async () => {
	const { router } = await setup();
	const query = await openPalette();
	await expect.element(results().getByRole("option", { name: "product-catalog", exact: true })).not.toBeInTheDocument();
	await results().getByRole("option", { name: "Go to resource…", exact: true }).click();
	const resourceQuery = palette().getByRole("combobox", { name: "Search resources", exact: true });
	await expect.element(resourceQuery).toHaveFocus();
	await expect.element(results().getByRole("option")).toHaveLength(resources.length);
	await userEvent.keyboard("{Escape}");
	await expect.element(query).toHaveFocus();
	await results().getByRole("option", { name: "Go to resource…", exact: true }).click();
	await resourceQuery.fill("catalog");
	await results().getByRole("option", { name: "product-catalog", exact: true }).click();
	expect(router.state.location.pathname).toBe(`${base}/resource/${catalogId}`);
	expect(new URLSearchParams(router.state.location.search).get("env")).toBe("production");
	await expect.element(palette()).not.toBeInTheDocument();
});

test("the palette asks the server for the typed text and shows a resource beyond the first page", async () => {
	const many = Array.from({ length: 40 }, (_, i) =>
		create(ResourceSchema, {
			id: `res-many-${String(i)}`,
			workspaceId,
			name: `svc-${String(i).padStart(2, "0")}`,
			slug: `svc-${String(i).padStart(2, "0")}`,
		}),
	);
	const { api } = await setup(`${base}/resources?env=production`, many);
	const query = await openPalette();
	await results().getByRole("option", { name: "Go to resource…", exact: true }).click();
	const resourceQuery = palette().getByRole("combobox", {
		name: "Search resources",
		exact: true,
	});
	await expect.element(results().getByRole("option", { name: "svc-00", exact: true })).toBeVisible();
	await expect.element(results().getByRole("option", { name: "svc-39", exact: true })).not.toBeInTheDocument();
	expect(api.requests(ResourceService, "listWorkspaceResources").every((request) => request.query === "")).toBe(true);
	await resourceQuery.fill("svc-39");
	await expect.element(results().getByRole("option", { name: "svc-39", exact: true })).toBeVisible();
	expect(api.requests(ResourceService, "listWorkspaceResources").at(-1)).toMatchObject({
		query: "svc-39",
		workspaceId,
	});
	expect(query).toBeDefined();
});

test("typing sends one request after a pause, not one per key", async () => {
	const { api } = await setup();
	const query = await openPalette();
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	const before = api.requests(ResourceService, "listWorkspaceResources").length;
	await query.click();
	await userEvent.keyboard("catalog");
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").at(-1)?.query).toBe("catalog");
	const typed = api
		.requests(ResourceService, "listWorkspaceResources")
		.slice(before)
		.map((r) => r.query);
	// A slow runner can leave a pause between keys; asking per key would send seven.
	expect(typed.length).toBeLessThanOrEqual(2);
});

test("typing searches workspaces after the pause, not once per key", async () => {
	const { api } = await setup();
	const query = await openPalette();
	await query.click();
	await userEvent.keyboard("http");
	await expect.element(query).toHaveValue("http");
	const searched = () =>
		api.requests(WorkspaceService, "listOrgWorkspaces").flatMap((r) => (r.query === "" ? [] : [r.query]));
	await expect.poll(() => searched().at(-1)).toBe("http");
	// A slow runner can leave a pause between keys; asking per key would send four.
	expect(searched().length).toBeLessThanOrEqual(2);
});

test("a caller with only resource grants finds its resources through the list request, one request per search", async () => {
	const grant = { entityType: EntityType.RESOURCE, entityId: catalogId, scope: Scope.READ };
	const { api } = await setup(`${base}/resources?env=production`, resources.slice(0, 1), [grant]);
	const query = await openPalette();
	await query.fill("cat");
	await expect.element(results().getByRole("option", { name: "product-catalog", exact: true })).toBeVisible();
	expect(api.requests(ResourceService, "getResource")).toHaveLength(0);
	await expect
		.poll(() => api.requests(ResourceService, "listWorkspaceResources").at(-1))
		.toMatchObject({ workspaceId, query: "cat" });
});

test("a phrase that mixes a command and a resource asks the server for its longest word", async () => {
	const { api } = await setup();
	const query = await openPalette();
	await query.fill("logs for product-catalog");
	await expect.element(results().getByRole("option", { name: "Logs for product-catalog", exact: true })).toBeVisible();
	const asked = () => api.requests(ResourceService, "listWorkspaceResources").map((request) => request.query);
	await expect.poll(asked).toContain("product-catalog");
	await query.fill("catalog id");
	await expect.element(results().getByRole("option", { name: /^Copy product-catalog resource ID/ })).toBeVisible();
	await expect.poll(asked).toContain("catalog");
	expect(asked()).not.toContain("logs for product-catalog");
});
