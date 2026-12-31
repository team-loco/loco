import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderResource, resourceFixture } from "./resource-fixture";

// One poll interval of the resource page, plus the time a reply takes to arrive.
const POLL_WINDOW_MS = 17_000;

test("an idle resource page polls its deployment list once and leaves a watched deployment to its stream", async () => {
	const fixture = resourceFixture();
	const { api, state } = fixture;
	const idle = api.hold<never>();
	api
		.on(EventService, {
			async *streamEvents() {
				yield await idle.response;
			},
		})
		.on(DeploymentService, {
			async *watchDeployment({ deploymentId }) {
				yield { deployment: state.deployments.find((d) => d.id === deploymentId), activity: [] };
				await idle.response;
			},
		});
	await renderResource(fixture);
	await expect.element(page.getByRole("region", { name: "Metrics", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(DeploymentService, "watchDeployment").length).toBeGreaterThan(0);
	await expect
		.poll(() => api.requests(DeploymentService, "listDeployments").some((request) => request.startTime !== undefined))
		.toBe(true);
	await new Promise((resolve) => setTimeout(resolve, 1000));
	expect(api.requests(DeploymentService, "getDeployment").length).toBeGreaterThan(0);
	const before = {
		lists: api.requests(DeploymentService, "listDeployments").length,
		deployments: api.requests(DeploymentService, "getDeployment").length,
	};
	await new Promise((resolve) => setTimeout(resolve, POLL_WINDOW_MS));
	const lists = api.requests(DeploymentService, "listDeployments").slice(before.lists);
	expect(api.requests(DeploymentService, "getDeployment")).toHaveLength(before.deployments);
	expect(lists.filter((request) => request.startTime === undefined)).toHaveLength(1);
}, 40_000);

test("a deployment whose first read failed is read again by the poll", async () => {
	const fixture = resourceFixture();
	const { api, state } = fixture;
	const idle = api.hold<never>();
	let reads = 0;
	api
		.on(EventService, {
			async *streamEvents() {
				yield await idle.response;
			},
		})
		.on(DeploymentService, {
			getDeployment: ({ deploymentId }) => {
				reads += 1;
				if (reads === 1) throw new ConnectError("unavailable", Code.Unavailable);
				return { deployment: state.deployments.find((d) => d.id === deploymentId) };
			},
			async *watchDeployment({ deploymentId }) {
				yield { deployment: state.deployments.find((d) => d.id === deploymentId), activity: [] };
				await idle.response;
			},
		});
	await renderResource(fixture);
	await expect.poll(() => reads, { timeout: POLL_WINDOW_MS }).toBeGreaterThan(1);
}, 40_000);
