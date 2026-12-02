import { notifyManager } from "@tanstack/react-query";
import { flushSync } from "react-dom";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderResource, resourceFixture } from "./resource-fixture";

test("delayed environments and metrics show loading states without repeating identical requests", async () => {
	// Exercise child observers seeing the environment before their parents.
	notifyManager.setNotifyFunction((callback) => {
		flushSync(callback);
	});
	try {
		const fixture = resourceFixture();
		const { api } = fixture;
		const environments = api.hold<{
			environments: { id: string; workspaceId: string; slug: string; name: string }[];
		}>();
		const metrics = api.hold<{}>();
		const events = api.hold<{}>();
		const idleStream = api.hold<never>();
		api
			.on(ResourceService, {
				listWorkspaceResources: () => ({ resources: [fixture.state.resource], attentionCount: 2 }),
			})
			.on(EnvironmentService, { listEnvironments: async () => await environments.response })
			.on(ObservabilityService, { queryMetrics: async () => await metrics.response })
			.on(EventService, {
				listEvents: async () => await events.response,
				async *streamEvents() {
					yield await idleStream.response;
				},
			})
			.on(DeploymentService, {
				async *watchDeployment() {
					yield await idleStream.response;
				},
			});
		await renderResource(fixture);
		await expect.element(page.getByRole("status").filter({ hasText: "Loading resource" })).toBeInTheDocument();
		environments.release({
			environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "production" }],
		});
		const panel = page.getByRole("region", { name: "Metrics", exact: true });
		await expect.element(panel).toBeVisible();
		await expect.element(page.getByRole("button", { name: "Workspace activity, 2 active", exact: true })).toBeVisible();
		await expect.element(page.elementLocator(panel.element().querySelector("[data-slot=skeleton]")!)).toBeVisible();
		await expect.element(panel.getByText("—", { exact: true })).not.toBeInTheDocument();
		metrics.release({});
		events.release({});
		await expect.element(panel.getByText("No data in this range", { exact: true })).toHaveLength(2);
		// Watch for requests throughout the three-second loading window.
		await new Promise<void>((resolve) => setTimeout(resolve, 3000));
		for (const [method, calls] of api.allRequests()) {
			const keys = calls.map((request) =>
				JSON.stringify(request, (_, value: unknown) => (typeof value === "bigint" ? String(value) : value)),
			);
			expect(new Set(keys).size, `${method} repeats an identical request`).toBe(keys.length);
		}
		expect(
			api.requests(ResourceService, "listWorkspaceResources").filter((request) => request.includeAttentionCount),
		).toMatchObject([{ workspaceId: "ws-1", environmentId: "env-1", pageSize: 1 }]);
	} finally {
		notifyManager.setNotifyFunction((callback) => {
			callback();
		});
	}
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
