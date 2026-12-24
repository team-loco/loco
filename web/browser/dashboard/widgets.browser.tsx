import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { DeploymentSchema, DeploymentService, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const SHA = "b".repeat(40);
const HOUR = 3_600_000;

function deployment(name: string, minutesAgo: number, status: DeploymentStatus) {
	return create(DeploymentSchema, {
		id: `dep-${name}`,
		resourceId: `res-${name}`,
		resourceName: name,
		environmentId: "env-1",
		status,
		createdAt: timestampFromMs(Date.now() - minutesAgo * 60_000),
		commit: { sha: SHA, message: "Cache session lookups" },
		requestedBy: { type: "user", id: "user-1", name: "Ana Ruiz" },
	});
}

const rollout = [
	deployment("api", 1, DeploymentStatus.RUNNING),
	deployment("web", 2, DeploymentStatus.RUNNING),
	deployment("search", 3, DeploymentStatus.FAILED),
];

const deployments = () => page.getByRole("region", { name: "Deployments", exact: true });
const table = () => page.getByRole("table", { name: "Deployments", exact: true });

test("a rollout is one row that opens to its resources, failures first", async () => {
	const api = dashboardApi().on(DeploymentService, { listDeployments: () => ({ deployments: rollout }) });
	const { router } = await setup("dashboard", desktop, api);
	const row = table().getByRole("row").filter({ hasText: "Cache session lookups" });
	await expect.element(row).toMatchTextContent("2 of 3 done");
	await expect.element(row).toMatchTextContent("1 failed");
	await expect.element(row).toMatchTextContent("Ana Ruiz");
	await expect.element(table().getByRole("link", { name: "api", exact: true })).not.toBeInTheDocument();
	await row.getByText("Cache session lookups").click();
	await expect.element(table().getByRole("link", { name: "api", exact: true })).toBeVisible();
	const names = table()
		.getByRole("link")
		.elements()
		.map((link) => link.textContent);
	expect(names).toEqual(["search", "api", "web"]);
	expect(router.state.location.pathname).toBe("/org/org-1/wks/wks-1");
	await table().getByRole("link", { name: "web", exact: true }).click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-web");
});

test("a rollout the loaded page may cut off counts its resources as at least that many", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: rollout, nextPageToken: "older" }),
	});
	await setup("dashboard", desktop, api);
	await expect.element(table()).toMatchTextContent("2 of 3+ done");
});

test("under a status filter the server lists the deployments and the rollout counts those", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: (request) => ({
			deployments:
				request.statuses.length === 0 ? rollout : [rollout[2]!, deployment("cron", 4, DeploymentStatus.FAILED)],
		}),
		queryDeploymentBuckets: () => ({
			buckets: [{ deploymentCount: 40, statusCounts: [{ status: DeploymentStatus.FAILED, count: 7 }] }],
		}),
	});
	await setup("dashboard", desktop, api);
	await deployments()
		.getByRole("button", { name: /^Failed/ })
		.click();
	await expect.element(table()).toMatchTextContent("2 failed");
	await expect.element(deployments().getByRole("button", { name: /^Failed/ })).toMatchTextContent("7");
	const listed = api.requests(DeploymentService, "listDeployments").filter((r) => r.pageSize === 200);
	expect(listed.at(-1)!.statuses).toEqual([DeploymentStatus.FAILED, DeploymentStatus.DEGRADED]);
});

test("error events show the environment's last day and open in Events", async () => {
	const api = dashboardApi().on(EventService, {
		listEvents: (request) =>
			request.filter?.severities.includes("error") === true
				? {
						totalCount: 3,
						events: [
							{
								id: "evt-1",
								title: "Replica not ready",
								message: "readiness probe failing",
								resourceName: "search",
								severity: "error",
								occurredAt: timestampFromMs(Date.now() - HOUR),
							},
						],
					}
				: {},
	});
	const { router } = await setup("dashboard", desktop, api);
	const section = page.getByRole("region", { name: "Error events", exact: true });
	const row = section.getByRole("row").filter({ hasText: "search" });
	await expect.element(row).toMatchTextContent("Replica not ready: readiness probe failing");
	const request = api
		.requests(EventService, "listEvents")
		.find((r) => r.filter?.severities.includes("error") === true)!;
	expect(request.environmentId).toBe("env-1");
	expect(request.startTime).toBeDefined();
	await row.getByText("search").click();
	await expect.poll(() => router.state.location.pathname).toMatch(/\/observability$/);
	const params = new URLSearchParams(router.state.location.search);
	expect([params.get("view"), params.get("q"), params.get("event")]).toEqual(["events", "severity:error", "evt-1"]);
});

test("jobs lists scheduled jobs with their last and next run", async () => {
	const job = (name: string, schedule: string) =>
		create(ResourceSchema, {
			id: `job-${name}`,
			name,
			type: ResourceType.JOB,
			environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule } } } }],
		});
	const api = dashboardApi().on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: request.type === ResourceType.JOB ? [job("nightly-etl", "0 3 * * *"), job("by-hand", "")] : [],
		}),
		queryJobActivity: () => ({
			jobs: [
				{
					resourceId: "job-nightly-etl",
					lastFinishedRun: { id: "run-9", outcome: JobRunOutcome.FAILED },
					nextRuns: [timestampFromMs(Date.now() + 5 * HOUR + 60_000)],
				},
			],
		}),
	});
	const { router } = await setup("dashboard", desktop, api);
	const section = page.getByRole("region", { name: "Jobs", exact: true });
	const row = section.getByRole("row").filter({ hasText: "nightly-etl" });
	await expect.element(row).toMatchTextContent("in 5h");
	await expect.element(section).not.toHaveTextContent("by-hand");
	await row.getByRole("link", { name: "Open the last run: Failed" }).click();
	await expect.poll(() => router.state.location.pathname).toMatch(/\/resource\/job-nightly-etl$/);
	expect(new URLSearchParams(router.state.location.search).get("run")).toBe("run-9");
});
