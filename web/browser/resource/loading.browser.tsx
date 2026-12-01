import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderDashboard, renderResource, resourceFixture } from "./resource-fixture";

test("delayed environments and metrics show loading states without repeating identical requests", async () => {
	const fixture = resourceFixture();
	const { api } = fixture;
	const environments = api.hold<{
		environments: { id: string; workspaceId: string; slug: string; name: string }[];
	}>();
	const metrics = api.hold<{}>();
	const events = api.hold<{}>();
	api
		.on(EnvironmentService, { listEnvironments: async () => await environments.response })
		.on(ObservabilityService, { queryMetrics: async () => await metrics.response })
		.on(EventService, { listEvents: async () => await events.response });
	await renderResource(fixture);
	await expect.element(page.getByRole("status").filter({ hasText: "Loading resource" })).toBeInTheDocument();
	environments.release({
		environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" }],
	});
	const panel = page.getByRole("region", { name: "Metrics", exact: true });
	await expect.element(panel).toBeVisible();
	await expect.element(page.elementLocator(panel.element().querySelector("[data-slot=skeleton]")!)).toBeVisible();
	await expect.element(panel.getByText("—", { exact: true })).not.toBeInTheDocument();
	metrics.release({});
	events.release({});
	await expect.element(panel.getByText("No data in this range", { exact: true })).toHaveLength(2);
	expect(api.requests(EnvironmentService, "listEnvironments")).toHaveLength(1);
	expect(api.requests(ResourceService, "getResource")).toHaveLength(1);
	expect(api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	expect(api.requests(DeploymentService, "getDeployment")).toHaveLength(1);
	for (const calls of [
		api.requests(ResourceService, "listWorkspaceResources"),
		api.requests(DeploymentService, "listDeployments"),
		api.requests(ObservabilityService, "queryMetrics"),
		api.requests(EventService, "listEvents"),
	]) {
		const keys = calls.map((request) =>
			JSON.stringify(request, (_, value: unknown) => (typeof value === "bigint" ? String(value) : value)),
		);
		expect(new Set(keys).size).toBe(keys.length);
	}
});

test("the workspace URL selects production while its resource list is still pending", async () => {
	const fixture = resourceFixture();
	const listing = fixture.api.hold<{}>();
	fixture.api.on(ResourceService, { listWorkspaceResources: async () => await listing.response });
	const { router } = await renderDashboard(fixture);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("env")).toBe("production");
	expect(fixture.api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
});

test("a failed resource read keeps its known name above the error", async () => {
	const fixture = resourceFixture();
	fixture.api.on(ResourceService, {
		getResource: () => {
			throw new ConnectError("fixture outage", Code.Unavailable);
		},
	});
	await renderResource(fixture);
	await expect.element(page.getByRole("heading", { name: "Couldn’t load this resource", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { level: 1 })).toHaveTextContent("Public Shop");
});
