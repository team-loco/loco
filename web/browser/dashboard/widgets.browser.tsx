import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	DeploymentPlacementSchema,
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	DeploymentTrigger,
} from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { JobRunOutcome } from "@gen/loco/deployment/v1/job_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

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

const broken = (name: string, message: string) => ({
	...deployment(name, 1, DeploymentStatus.FAILED),
	placements: [create(DeploymentPlacementSchema, { region: "us-ca-1", problem: { message } })],
});

const rollout = [
	deployment("api", 1, DeploymentStatus.RUNNING),
	deployment("web", 2, DeploymentStatus.RUNNING),
	deployment("search", 3, DeploymentStatus.FAILED),
];

const deployments = () => page.getByRole("region", { name: "Deployments", exact: true });
const table = () => page.getByRole("table", { name: "Deployments", exact: true });

function showMessageColumn() {
	localStorage.setItem("loco-layout", JSON.stringify({ "table.dashboard-deployments.columns": { message: true } }));
}

test("the Message column is off until it is picked, and picking it shows each rollout's message", async () => {
	const api = dashboardApi().on(DeploymentService, { listDeployments: () => ({ deployments: rollout }) });
	await setup("dashboard", desktop, api);
	await expect.element(table().getByRole("columnheader", { name: "Deployed by", exact: true })).toBeVisible();
	await expect.element(table().getByRole("columnheader", { name: "Message", exact: true })).not.toBeInTheDocument();
	await expect.element(table()).not.toHaveTextContent("Cache session lookups");
	const headers = table()
		.getByRole("columnheader")
		.elements()
		.map((header) => header.textContent);
	expect(headers.slice(-3)).toEqual(["Deployed by", "When", ""]);
	const pickerWidth = () =>
		table().getByRole("button", { name: "Add a column", exact: true }).element().closest("th")!.getBoundingClientRect()
			.width;
	const withoutMessage = pickerWidth();
	const picker = table().getByRole("button", { name: "Add a column", exact: true });
	await picker.click();
	await page.getByRole("option", { name: "Message", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(table().getByRole("columnheader", { name: "Message", exact: true })).toBeVisible();
	await expect.element(table()).toMatchTextContent("Cache session lookups");
	// The spare width goes to a data column in both states, so the picker column keeps its width.
	expect(pickerWidth()).toBeCloseTo(withoutMessage, 0);
});

test("a rollout is one row that opens to its resources, failures first", async () => {
	showMessageColumn();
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

test("a rollout shows and is ordered by when it became ready", async () => {
	showMessageColumn();
	const ready = (d: ReturnType<typeof deployment>, minutesAgo: number) => ({
		...d,
		startedAt: timestampFromMs(Date.now() - minutesAgo * 60_000),
	});
	const slow = [deployment("api", 50, DeploymentStatus.RUNNING), deployment("web", 51, DeploymentStatus.RUNNING)];
	const quick = deployment("cron", 30, DeploymentStatus.RUNNING);
	quick.commit!.sha = "c".repeat(40);
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: [ready(quick, 20), ready(slow[0]!, 3), ready(slow[1]!, 40)] }),
	});
	await setup("dashboard", desktop, api);
	await expect.element(table().getByRole("row").nth(1)).toMatchTextContent("Cache session lookups");
	await expect.element(table().getByRole("row").nth(1)).toMatchTextContent(/[23]m ago/);
	await expect.element(table().getByRole("row").nth(2)).toMatchTextContent("cron");
});

test("a rollback of several resources says so", async () => {
	showMessageColumn();
	const rollback = rollout.map((d) => ({ ...d, trigger: DeploymentTrigger.ROLLBACK }));
	const api = dashboardApi().on(DeploymentService, { listDeployments: () => ({ deployments: rollback }) });
	await setup("dashboard", desktop, api);
	await expect.element(table()).toMatchTextContent("Rollback to bbbbbbb");
});

test("a failed rollout shows the first resource's problem", async () => {
	showMessageColumn();
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({
			deployments: [broken("web", "Image not found"), broken("api", "Out of memory")],
		}),
	});
	await setup("dashboard", desktop, api);
	await expect.element(table()).toMatchTextContent("Out of memory");
	await expect.element(table()).not.toHaveTextContent("Image not found");
});

test("an opened rollout stays open when its oldest deployment is no longer loaded", async () => {
	showMessageColumn();
	let listed = rollout;
	const api = dashboardApi().on(DeploymentService, { listDeployments: () => ({ deployments: listed }) });
	const { queryClient } = await setup("dashboard", desktop, api);
	await table().getByText("Cache session lookups").click();
	await expect.element(table().getByRole("link", { name: "search", exact: true })).toBeVisible();
	listed = rollout.slice(0, 2);
	await queryClient.invalidateQueries();
	await expect.element(table().getByRole("link", { name: "search", exact: true })).not.toBeInTheDocument();
	await expect.element(table().getByRole("link", { name: "api", exact: true })).toBeVisible();
});

test("switching environment never shows the previous environment's rows or an empty state", async () => {
	showMessageColumn();
	const held = new Promise<never>(() => {});
	const api = dashboardApi()
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
					{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
				],
			}),
		})
		.on(DeploymentService, {
			listDeployments: async (request) => (request.environmentId === "env-1" ? { deployments: rollout } : await held),
		})
		.on(ResourceService, {
			listWorkspaceResources: async (request) => (request.environmentId === "env-2" ? await held : { resources: [] }),
		});
	const { router } = await setup("dashboard", desktop, api);
	await expect.element(table()).toMatchTextContent("Cache session lookups");
	const jobs = page.getByRole("region", { name: "Jobs", exact: true });
	await expect.element(jobs).toMatchTextContent("No scheduled jobs in");
	await router.navigate("/org/org-1/wks/wks-1?env=staging");
	await expect.element(jobs).not.toHaveTextContent("No scheduled jobs in");
	await expect.element(page.getByText("Cache session lookups")).not.toBeInTheDocument();
});

test("a half hour of the activity chart narrows the table and its counts to that window", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: (request) => ({
			deployments: request.endTime === undefined ? rollout : [deployment("cron", 90, DeploymentStatus.FAILED)],
		}),
		queryDeploymentBuckets: () => ({
			buckets: [
				{ index: 10, deploymentCount: 2, statusCounts: [{ status: DeploymentStatus.RUNNING, count: 2 }] },
				{ index: 45, deploymentCount: 1, statusCounts: [{ status: DeploymentStatus.FAILED, count: 1 }] },
			],
		}),
	});
	await setup("dashboard", desktop, api);
	const chart = page.getByRole("group", { name: "Deployments per half hour" });
	const all = deployments().getByRole("button", { name: /^All/ });
	const failed = deployments().getByRole("button", { name: /^Failed/ });
	await expect.element(all).toMatchTextContent("3");
	await expect.poll(() => chart.element().querySelector(".recharts-bar-rectangle")).not.toBeNull();
	// The half hour at index 45 of 49.
	const { width, height } = chart.element().getBoundingClientRect();
	const position = { x: (width * 45.5) / 49, y: height - 24 };
	await chart.hover({ position });
	// The chart takes a click on the half hour its tooltip shows.
	await expect.element(chart).toMatchTextContent("Failed1");
	await chart.click({ position });
	await expect.element(table().getByRole("link", { name: "cron", exact: true })).toBeVisible();
	await expect.element(all).toMatchTextContent("1");
	await failed.click();
	await expect.element(failed).toMatchTextContent("1");
	await expect
		.poll(() => api.requests(DeploymentService, "listDeployments").at(-1)!.statuses)
		.toEqual([DeploymentStatus.FAILED, DeploymentStatus.DEGRADED]);
	const narrowed = api.requests(DeploymentService, "listDeployments").at(-1)!;
	const day = api.requests(DeploymentService, "queryDeploymentBuckets").find((r) => r.bucketCount === 49)!;
	expect(narrowed.startTime!.seconds).toBe(day.startTime!.seconds + 45n * 1800n);
	expect(narrowed.endTime!.seconds).toBe(narrowed.startTime!.seconds + 1800n);
	await deployments()
		.getByRole("button", { name: /^Show the whole day/ })
		.click();
	await expect.element(all).toMatchTextContent("3");
});

test("Enter picks the half hour the arrow keys point at", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: rollout }),
		queryDeploymentBuckets: () => ({
			buckets: [{ index: 0, deploymentCount: 3, statusCounts: [{ status: DeploymentStatus.RUNNING, count: 3 }] }],
		}),
	});
	await setup("dashboard", desktop, api);
	const chart = page.getByRole("group", { name: "Deployments per half hour" });
	await expect.poll(() => chart.element().querySelector("svg[tabindex]")).not.toBeNull();
	chart.element().querySelector<SVGElement>("svg[tabindex]")!.focus();
	await expect.element(chart).toMatchTextContent("Running3");
	await userEvent.keyboard("{Enter}");
	await expect.element(deployments().getByRole("button", { name: /^Show the whole day/ })).toBeVisible();
});

test("the activity chart names the deployments of a half hour by status", async () => {
	const statusCounts = [
		DeploymentStatus.BUILDING,
		DeploymentStatus.DEPLOYING,
		DeploymentStatus.RUNNING,
		DeploymentStatus.FAILED,
		DeploymentStatus.CANCELED,
		DeploymentStatus.SUPERSEDED,
		DeploymentStatus.DEGRADED,
	].map((status) => ({ status, count: 1 }));
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: rollout }),
		queryDeploymentBuckets: () => ({ buckets: [{ index: 0, deploymentCount: 7, statusCounts }] }),
	});
	await setup("dashboard", desktop, api);
	const chart = page.getByRole("group", { name: "Deployments per half hour" });
	await expect.poll(() => chart.element().querySelector("svg[tabindex]")).not.toBeNull();
	chart.element().scrollIntoView();
	chart.element().querySelector<SVGElement>("svg[tabindex]")!.focus({ preventScroll: true });
	await expect.element(chart).toMatchTextContent("Failed2In progress2Running1Completed1Canceled1");
	// The tooltip's last line reaches over the table below, which must not paint over it.
	const tooltip = chart.element().querySelector<HTMLElement>(".recharts-tooltip-wrapper")!;
	tooltip.style.pointerEvents = "auto";
	const last = chart.getByText("Canceled1").element().getBoundingClientRect();
	expect(tooltip.contains(document.elementFromPoint(last.x + last.width / 2, last.y + last.height / 2))).toBe(true);
});

test("the activity chart counts only the deployments of the picked status", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: rollout }),
		queryDeploymentBuckets: () => ({
			buckets: [
				{
					index: 0,
					deploymentCount: 3,
					statusCounts: [
						{ status: DeploymentStatus.RUNNING, count: 2 },
						{ status: DeploymentStatus.FAILED, count: 1 },
					],
				},
				{ index: 1, deploymentCount: 4, statusCounts: [{ status: DeploymentStatus.RUNNING, count: 4 }] },
			],
		}),
	});
	await setup("dashboard", desktop, api);
	await deployments()
		.getByRole("button", { name: /^Failed/ })
		.click();
	const chart = page.getByRole("group", { name: "Deployments per half hour" });
	await expect.poll(() => chart.element().querySelector("svg[tabindex]")).not.toBeNull();
	chart.element().querySelector<SVGElement>("svg[tabindex]")!.focus();
	await expect.element(chart).toMatchTextContent("Failed1");
	await expect.element(chart).not.toHaveTextContent("Running");
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(chart).toMatchTextContent("No deployments with this status");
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
	expect(request.readableResources).toBe(true);
	expect(request.startTime).toBeDefined();
	await row.getByText("search").click();
	await expect.poll(() => router.state.location.pathname).toMatch(/\/observability$/);
	const params = new URLSearchParams(router.state.location.search);
	expect([params.get("view"), params.get("q"), params.get("event")]).toEqual(["events", "severity:error", "evt-1"]);
});

const scheduledJob = (name: string, schedule: string) =>
	create(ResourceSchema, {
		id: `job-${name}`,
		name,
		type: ResourceType.JOB,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "job", value: { schedule } } } }],
	});

test("a job's runs are loading until the activity answers", async () => {
	const api = dashboardApi().on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources: request.type === ResourceType.JOB ? [scheduledJob("nightly-etl", "0 3 * * *")] : [],
		}),
		queryJobActivity: async () => await new Promise<never>(() => {}),
	});
	await setup("dashboard", desktop, api);
	const row = page
		.getByRole("region", { name: "Jobs", exact: true })
		.getByRole("row")
		.filter({ hasText: "nightly-etl" });
	await expect.element(row).toBeVisible();
	await expect.element(row).not.toHaveTextContent("No runs yet");
	expect(row.element().querySelectorAll('[data-slot="skeleton"]')).toHaveLength(2);
});

test("jobs lists scheduled jobs with their last and next run", async () => {
	const api = dashboardApi().on(ResourceService, {
		listWorkspaceResources: (request) => ({
			resources:
				request.type === ResourceType.JOB
					? [scheduledJob("nightly-etl", "0 3 * * *"), scheduledJob("by-hand", "")]
					: [],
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

test("hovering a failed row's status shows its reason while Message is off", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({ deployments: [broken("web", "Image not found")] }),
	});
	await setup("dashboard", desktop, api);
	await expect.element(table().getByRole("columnheader", { name: "Message", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByText("Image not found")).not.toBeInTheDocument();
	await table().getByText("Failed", { exact: true }).hover();
	await expect.element(page.getByText("Image not found")).toBeVisible();
});

test("hovering a failed rollout's status shows how many failed and the first reason", async () => {
	const api = dashboardApi().on(DeploymentService, {
		listDeployments: () => ({
			deployments: [broken("web", "Image not found"), broken("api", "Out of memory")],
		}),
	});
	await setup("dashboard", desktop, api);
	await table().getByText("Failed", { exact: true }).hover();
	await expect
		.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent)
		.toBe("2 failed\nOut of memory");
});
