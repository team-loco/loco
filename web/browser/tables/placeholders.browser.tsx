import { Route, Routes } from "react-router";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { Resources } from "@/pages/Resources";
import { deployments } from "../dashboard/dashboard-fixture";
import { renderConsole } from "../fixture";
import { base, tableApi } from "./table-fixture";

async function renderResources(api: ReturnType<typeof tableApi>) {
	await page.viewport(1280, 900);
	localStorage.setItem("loco:active-org:v1", "org-1");
	localStorage.setItem("loco:active-workspace:v1", "wks-1");
	return await renderConsole(
		<Routes>
			<Route path="resources" element={<Resources />} />
		</Routes>,
		{ api, route: `${base}/resources`, path: "/org/:orgId/wks/:workspaceId/*" },
	);
}

test("while the lists load, only a type the workspace has shows placeholder rows", async () => {
	const api = tableApi();
	const lists = api.hold<{ resources: never[]; totalCount: number }>();
	api.on(ResourceService, {
		listWorkspaceResources: async (request) =>
			request.includeFacets
				? { resources: [], totalCount: 2, facets: { types: [{ type: ResourceType.SERVICE, count: 2 }] } }
				: await lists.response,
	});
	await renderResources(api);
	await expect.element(page.getByRole("heading", { name: /^Services/ })).toBeVisible();
	await expect
		.poll(() => api.requests(ResourceService, "listWorkspaceResources").some((request) => request.includeFacets))
		.toBe(true);
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: /^Jobs/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("table", { name: "Jobs", exact: true })).not.toBeInTheDocument();
});

test("a row shows placeholders for its image and deploy time until its deployment loads", async () => {
	const api = tableApi();
	const slow = api.hold<{ deployment: (typeof deployments)[number] }>();
	api.on(DeploymentService, {
		getDeployment: async (request) => {
			if (request.deploymentId === "dep-0") return await slow.response;
			return { deployment: deployments.find((deployment) => deployment.id === request.deploymentId) };
		},
	});
	await renderResources(api);
	const waiting = page.getByRole("row").filter({ hasText: "checkout-payments-reconciliation-worker-eu" });
	const loaded = page.getByRole("row").filter({ hasText: /^.*api/ });
	await expect.element(loaded.getByText("application:production")).toBeVisible();
	expect(loaded.element().querySelector("[data-slot=skeleton]")).toBeNull();
	await expect.element(waiting).toBeVisible();
	expect(waiting.element().querySelectorAll("[data-slot=skeleton]").length).toBeGreaterThanOrEqual(2);
	expect(waiting.element().textContent).not.toContain("application:production");
	slow.release({ deployment: deployments[0]! });
	await expect.element(waiting.getByText("application:production")).toBeVisible();
	expect(waiting.element().querySelector("[data-slot=skeleton]")).toBeNull();
});
