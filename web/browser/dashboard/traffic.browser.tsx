import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { dashboardApi, desktop, resources, setup } from "./dashboard-fixture";

const counts: Record<string, number> = {
	"cluster.upstream_rq_completed": 10,
	"cluster.upstream_rq_xx": 1,
	"cluster.upstream_cx_rx_bytes_total": 1000,
	"cluster.upstream_rq_time": 190,
};

test("traffic shows totals, comparison, deleted names and deployment markers", async () => {
	let failed = false;
	const api = dashboardApi()
		.on(ResourceService, { listWorkspaceResources: () => ({ resources: [resources[0]!], totalCount: 1 }) })
		.on(EventService, {
			listEvents: (request) => ({
				events: request.types.includes("resource.deleted")
					? [{ id: "deletion", type: "resource.deleted", subjectId: "retired", data: { name: "controls-retired" } }]
					: [],
			}),
		})
		.on(ObservabilityService, {
			queryMetrics: (request) => {
				const end = Number(request.params!.endTime!.seconds) * 1000 + request.params!.endTime!.nanos / 1_000_000;
				const start = Number(request.params!.startTime!.seconds) * 1000 + request.params!.startTime!.nanos / 1_000_000;
				return {
					series: [resources[0]!.id, "retired", "unknown"].map((resourceId) => ({
						resourceId,
						points: [50, 30, 10].map((fraction) => ({
							timestamp: timestampFromMs(end - ((end - start) * fraction) / 60),
							value: counts[request.params!.metricName]!,
						})),
					})),
				};
			},
		})
		.on(DeploymentService, {
			queryDeploymentBuckets: (request) => ({
				buckets: [
					{
						meanCreatedAt: timestampFromMs(Number(request.endTime!.seconds) * 1000 - 60 * 60_000),
						deploymentCount: 3,
						deployments: ["v3", "v2", "v1"].map((tag, i) => ({
							resourceName: resources[0]!.name,
							image: `registry.example/app:${tag}`,
							status: failed ? DeploymentStatus.FAILED : DeploymentStatus.RUNNING,
							createdAt: timestampFromMs(Number(request.endTime!.seconds) * 1000 - (60 + i) * 60_000),
						})),
						statusCounts: [{ status: failed ? DeploymentStatus.FAILED : DeploymentStatus.RUNNING, count: 3 }],
					},
				],
			}),
		});
	const result = await setup("dashboard", desktop, api);
	const totals = page.getByRole("region", { name: "Totals", exact: true });
	for (const [label, value] of [
		["Requests", "90"],
		["Errors", "9"],
	]) {
		const card = totals.getByRole("group", { name: `${label}: ${value},`, exact: false });
		await expect.element(card.getByText("0% vs prior 24h", { exact: true })).toBeVisible();
	}
	const card = totals.getByRole("group", { name: "Requests: 90,", exact: false });
	expect(
		api
			.requests(ObservabilityService, "queryMetrics")
			.some(
				(req) => req.params!.metricName === "cluster.upstream_rq_completed" && req.params!.aggregation === "increase",
			),
	).toBe(true);
	await card.hover();
	await expect.element(card.getByRole("link", { name: new RegExp(`^${resources[0]!.name}`) })).toBeVisible();
	const markers = () => card.element().querySelectorAll('[data-slot="deploy-marker"]');
	await expect.poll(() => markers().length).toBeGreaterThan(0);
	expect(markers()[0]!.getAttribute("aria-label")).toMatch(/deployed|deploys/);
	expect(card.element().querySelectorAll('[data-slot="deploy-marker"][data-failed]')).toHaveLength(0);
	await page.elementLocator(markers()[0]!).hover();
	await expect.element(page.getByText(/3 deploys/)).toBeVisible();
	await expect.element(page.getByText(`Resource ${resources[0]!.name}`, { exact: false }).first()).toBeVisible();
	await expect.element(page.getByText(/Image v3/)).toBeVisible();
	for (const name of ["controls-retired (deleted)", "Deleted resource"]) {
		await expect.element(card.getByText(name, { exact: true })).toBeVisible();
		await expect
			.element(card.getByRole("link", { name: new RegExp(name.replace(/[()]/g, "\\$&")) }))
			.not.toBeInTheDocument();
	}
	failed = true;
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await result.unmount();
	await setup("dashboard", desktop, api);
	await expect
		.poll(() => card.element().querySelector('[data-slot="deploy-marker"][data-failed]')?.getAttribute("aria-label"))
		.toMatch(/failed/);
});

test("traffic leaves the comparison blank without prior data", async () => {
	await setup("dashboard", desktop);
	const totals = page.getByRole("region", { name: "Totals", exact: true });
	for (const label of ["Requests", "Errors"]) {
		const card = totals.getByRole("group", { name: `${label}: —`, exact: true });
		await expect.element(card).toBeVisible();
		expect(card.element().querySelector('[data-slot="stat-value"]')!.nextElementSibling!.textContent).toBe("");
	}
});
