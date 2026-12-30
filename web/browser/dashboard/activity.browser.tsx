import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	ActivityKind,
	ActivityService,
	ActivityState,
	type ActivityEventSchema,
} from "@gen/loco/activity/v1/activity_pb";
import { BuildStatus } from "@gen/loco/build/v1/build_pb";
import { DeploymentSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunOutcome, JobRunTrigger } from "@gen/loco/deployment/v1/job_pb";
import { DashboardWidgetSchema, DeploymentsFilter, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { EventSchema, EventService } from "@gen/loco/event/v1/event_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import {
	dashboardApi,
	deploymentBuckets,
	deploymentEvents,
	desktop,
	setup,
	startCustomizing,
} from "./dashboard-fixture";

const SHA = "a1b2c3d4".repeat(5);

const ago = (minutes: number) => timestampFromMs(Date.now() - minutes * 60_000);

const deployment = create(DeploymentSchema, {
	id: "dep-api-00000001",
	resourceId: "res-api",
	resourceName: "api",
	environmentId: "env-1",
	status: DeploymentStatus.RUNNING,
	createdAt: ago(5),
	startedAt: ago(5),
	commit: { sha: SHA, message: "Cache session lookups" },
	requestedBy: { type: "user", id: "user-1", name: "Ana Ruiz" },
});

type Event = MessageInitShape<typeof ActivityEventSchema>;

const buildEvent: Event = {
	at: ago(10),
	state: ActivityState.FAILED,
	detail: {
		case: "build",
		value: {
			id: "build-web-00000002",
			resourceId: "res-web",
			resourceName: "web",
			status: BuildStatus.FAILED,
			gitCommit: "feedface".repeat(5),
			gitBranch: "main",
			createdAt: ago(10),
			startedAt: ago(10),
			finishedAt: ago(8),
			requestedBy: { type: "user", id: "user-2", name: "Bo Chen" },
		},
	},
};

const runEvent: Event = {
	at: ago(20),
	state: ActivityState.SUCCEEDED,
	detail: {
		case: "jobRun",
		value: {
			id: "run-nightly-00000003",
			resourceId: "res-nightly",
			resourceName: "nightly",
			deploymentId: "dep-nightly-00000009",
			region: "us-ca-1",
			trigger: JobRunTrigger.SCHEDULE,
			outcome: JobRunOutcome.SUCCEEDED,
			attemptCount: 1,
			startedAt: ago(20),
			finishedAt: ago(19),
		},
	},
};

const missedEvent: Event = {
	at: ago(30),
	state: ActivityState.OTHER,
	detail: {
		case: "jobRun",
		value: {
			id: "run-missed-00000004",
			resourceId: "res-nightly",
			resourceName: "nightly",
			region: "us-ca-1",
			trigger: JobRunTrigger.SCHEDULE,
			outcome: JobRunOutcome.MISSED,
		},
	},
};

const events = [...deploymentEvents([deployment]), buildEvent, runEvent, missedEvent];

function layout(kinds: ActivityKind[]): DashboardWidget[] {
	return [
		create(DashboardWidgetSchema, {
			id: "activity",
			columns: 12,
			settings: { case: "deployments", value: { filter: DeploymentsFilter.ALL, rows: 10, kinds } },
		}),
	];
}

const ALL_KINDS = [ActivityKind.DEPLOYMENT, ActivityKind.BUILD, ActivityKind.JOB_RUN];

function activityApi(kinds: ActivityKind[]) {
	const api = dashboardApi().on(ActivityService, {
		listActivity: (request) => ({
			events: events.filter((event) =>
				request.kinds.includes(
					{ deployment: ActivityKind.DEPLOYMENT, build: ActivityKind.BUILD, jobRun: ActivityKind.JOB_RUN }[
						event.detail!.case!
					],
				),
			),
		}),
		queryActivityBuckets: () => ({
			buckets: [
				{
					index: 40,
					counts: [
						{ kind: ActivityKind.DEPLOYMENT, state: ActivityState.SUCCEEDED, count: 4 },
						{ kind: ActivityKind.BUILD, state: ActivityState.FAILED, count: 2 },
						{ kind: ActivityKind.BUILD, state: ActivityState.IN_PROGRESS, count: 1 },
						{ kind: ActivityKind.JOB_RUN, state: ActivityState.OTHER, count: 5 },
					],
				},
			],
		}),
	});
	api.preferences.dashboards.set("env-1", layout(kinds));
	return api;
}

const activity = (name = "Activity") => page.getByRole("region", { name, exact: true });
const kindChip = (name: string) => page.getByRole("group", { name: "Kinds shown" }).getByRole("button", { name });
const tabs = () => page.getByRole("group", { name: "Filter activity by status" });

test("deployments only draws the widget as the Deployments widget", async () => {
	const api = activityApi([]);
	await setup("dashboard", desktop, api);
	const table = page.getByRole("table", { name: "Deployments", exact: true });
	await expect.element(table.getByRole("row").nth(1)).toMatchTextContent("api");
	for (const name of ["Status", "Resource", "Region", "Deployment", "Deployed by", "When"])
		await expect.element(table.getByRole("columnheader", { name, exact: true })).toBeVisible();
	for (const name of ["Kind", "Message", "Ref", "By"])
		await expect.element(table.getByRole("columnheader", { name, exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("group", { name: "Filter deployments by status" })).toBeVisible();
	await expect
		.poll(() => api.requests(ActivityService, "listActivity").at(-1)?.kinds)
		.toEqual([ActivityKind.DEPLOYMENT]);
});

test("the kind chips change what is requested, rename the card and save with the layout", async () => {
	const api = activityApi([]);
	await setup("dashboard", desktop, api);
	await expect.element(activity("Deployments")).toBeVisible();
	await expect.element(kindChip("Deployments")).toHaveAttribute("aria-pressed", "true");
	await kindChip("Builds").click();
	await expect.element(activity("Activity")).toBeVisible();
	await expect
		.poll(() => api.requests(ActivityService, "listActivity").at(-1)!.kinds)
		.toEqual([ActivityKind.DEPLOYMENT, ActivityKind.BUILD]);
	await expect
		.poll(() => api.requests(ActivityService, "queryActivityBuckets").at(-1)!.kinds)
		.toEqual([ActivityKind.DEPLOYMENT, ActivityKind.BUILD]);
	await expect.poll(() => api.requests(UserService, "updatePreferences")).toHaveLength(1);
	const saved = api.requests(UserService, "updatePreferences")[0]!.environment!.dashboard!.widgets;
	const settings = saved.find((w) => w.id === "activity")!.settings;
	expect(settings.case === "deployments" && settings.value.kinds).toEqual([
		ActivityKind.DEPLOYMENT,
		ActivityKind.BUILD,
	]);
	await kindChip("Deployments").click();
	await expect.poll(() => api.requests(ActivityService, "listActivity").at(-1)!.kinds).toEqual([ActivityKind.BUILD]);
	await expect.poll(() => api.requests(UserService, "updatePreferences")).toHaveLength(2);
});

test("kinds chosen on two widgets while the first save runs are both saved", async () => {
	const api = activityApi([]);
	const second = create(DashboardWidgetSchema, { ...layout([])[0]!, id: "activity-2" });
	api.preferences.dashboards.set("env-1", [...layout([]), second]);
	let release = () => {};
	const held = new Promise<void>((resolve) => {
		release = resolve;
	});
	api.on(UserService, {
		updatePreferences: async () => {
			await held;
			return {};
		},
	});
	await setup("dashboard", desktop, api);
	const chips = page.getByRole("group", { name: "Kinds shown" });
	await chips.nth(0).getByRole("button", { name: "Builds" }).click();
	await expect.poll(() => api.requests(UserService, "updatePreferences")).toHaveLength(1);
	await chips.nth(1).getByRole("button", { name: "Job runs" }).click();
	release();
	await expect.poll(() => api.requests(UserService, "updatePreferences")).toHaveLength(2);
	const widgets = api.requests(UserService, "updatePreferences")[1]!.environment!.dashboard!.widgets;
	const kinds = widgets.map((w) => (w.settings.case === "deployments" ? w.settings.value.kinds : []));
	expect(kinds).toEqual([
		[ActivityKind.DEPLOYMENT, ActivityKind.BUILD],
		[ActivityKind.DEPLOYMENT, ActivityKind.JOB_RUN],
	]);
});

test("a deployment event refetches the list and the counts at once", async () => {
	const api = activityApi(ALL_KINDS);
	let announce = () => {};
	const announced = new Promise<void>((resolve) => {
		announce = resolve;
	});
	api.on(EventService, {
		async *streamEvents() {
			await announced;
			yield { events: [create(EventSchema, { id: "evt-1", type: "deployment.created" })], cursor: "c1" };
			await new Promise<never>(() => {});
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(activity()).toBeVisible();
	await expect.poll(() => api.requests(ActivityService, "queryActivityBuckets").length).toBeGreaterThan(0);
	const lists = api.requests(ActivityService, "listActivity").length;
	const counts = api.requests(ActivityService, "queryActivityBuckets").length;
	announce();
	await expect.poll(() => api.requests(ActivityService, "listActivity").length).toBeGreaterThan(lists);
	await expect.poll(() => api.requests(ActivityService, "queryActivityBuckets").length).toBeGreaterThan(counts);
});

test("a failed count read shows the section's failure over the loaded rows", async () => {
	const api = activityApi(ALL_KINDS).on(ActivityService, {
		queryActivityBuckets: () => {
			throw new ConnectError("counts are down", Code.Unavailable);
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(activity().getByRole("alert")).toMatchTextContent("Couldn’t load activity");
	await expect.element(activity().getByRole("link", { name: "web", exact: true })).toBeVisible();
	expect(activity().getByRole("alert").elements()).toHaveLength(1);
});

test("Customize saves the widget's kinds with its other settings", async () => {
	const api = activityApi([ActivityKind.BUILD]);
	await setup("dashboard", desktop, api);
	await expect.element(activity()).toBeVisible();
	await startCustomizing();
	await page.getByRole("button", { name: "Activity settings", exact: true }).click();
	await page.getByRole("group", { name: "Opens on" }).getByRole("button", { name: "Failed" }).click();
	await page.getByRole("button", { name: "Close", exact: true }).click();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => api.requests(UserService, "updatePreferences")).toHaveLength(1);
	const [saved] = api.requests(UserService, "updatePreferences")[0]!.environment!.dashboard!.widgets;
	expect(saved!.settings.case === "deployments" && saved!.settings.value).toMatchObject({
		kinds: [ActivityKind.BUILD],
		filter: DeploymentsFilter.FAILED,
	});
});

test("the last kind stays chosen", async () => {
	const api = activityApi([ActivityKind.BUILD]);
	await setup("dashboard", desktop, api);
	await expect.element(kindChip("Builds")).toHaveAttribute("aria-pressed", "true");
	await kindChip("Builds").click();
	await expect.element(kindChip("Builds")).toHaveAttribute("aria-pressed", "true");
	expect(api.requests(UserService, "updatePreferences")).toHaveLength(0);
});

test("a saved kind list opens with its kinds chosen", async () => {
	await setup("dashboard", desktop, activityApi([ActivityKind.BUILD, ActivityKind.JOB_RUN]));
	await expect.element(activity()).toBeVisible();
	await expect.element(kindChip("Deployments")).toHaveAttribute("aria-pressed", "false");
	await expect.element(kindChip("Builds")).toHaveAttribute("aria-pressed", "true");
	await expect.element(kindChip("Job runs")).toHaveAttribute("aria-pressed", "true");
});

test("each tab counts the buckets' events of its state, and All counts every state", async () => {
	await setup("dashboard", desktop, activityApi(ALL_KINDS));
	await expect.element(tabs().getByRole("button", { name: /^All/ })).toMatchTextContent("12");
	await expect.element(tabs().getByRole("button", { name: /^In progress/ })).toMatchTextContent("1");
	await expect.element(tabs().getByRole("button", { name: /^Succeeded/ })).toMatchTextContent("4");
	await expect.element(tabs().getByRole("button", { name: /^Failed/ })).toMatchTextContent("2");
});

test("builds and runs are rows of their own, each with its kind's reference and actor", async () => {
	const api = activityApi(ALL_KINDS);
	const { router } = await setup("dashboard", desktop, api);
	const table = activity().getByRole("table", { name: "Activity", exact: true });
	for (const name of ["Status", "Kind", "Resource", "Region", "Ref", "By", "When"])
		await expect.element(table.getByRole("columnheader", { name, exact: true })).toBeVisible();
	await expect.element(table.getByRole("columnheader", { name: "Message", exact: true })).not.toBeInTheDocument();
	const row = (name: string) => table.getByRole("row").filter({ hasText: name });
	await expect.element(row("api")).toMatchTextContent("Deployment");
	await expect.element(row("api")).toMatchTextContent("Ana Ruiz");
	await expect.element(row("web")).toMatchTextContent("Build");
	await expect.element(row("web")).toMatchTextContent("feedfac");
	await expect.element(row("web")).toMatchTextContent("Bo Chen");
	await expect.element(row("web")).toMatchTextContent("Failed");
	await expect.element(row("nightly").first()).toMatchTextContent("Job run");
	await expect.element(row("nightly").first()).toMatchTextContent("00000009");
	await expect.element(row("nightly").first()).toMatchTextContent("Schedule");
	await expect.element(table.getByRole("row").filter({ hasText: "Missed" })).toMatchTextContent("—");
	await table.getByRole("link", { name: "web", exact: true }).click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-web");
	const params = new URLSearchParams(router.state.location.search);
	expect([params.get("hist"), params.get("build")]).toEqual(["builds", "build-web-00000002"]);
});

test("a job run opens its run on the job", async () => {
	const { router } = await setup("dashboard", desktop, activityApi(ALL_KINDS));
	const table = activity().getByRole("table", { name: "Activity", exact: true });
	await table.getByRole("link", { name: "nightly", exact: true }).first().click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-nightly");
	expect(new URLSearchParams(router.state.location.search).get("run")).toBe("run-nightly-00000003");
});

test("the per-kind columns are in the picker and start hidden", async () => {
	await setup("dashboard", desktop, activityApi(ALL_KINDS));
	const table = activity().getByRole("table", { name: "Activity", exact: true });
	await activity().getByRole("button", { name: "Add a column", exact: true }).click();
	for (const name of ["Message", "Commit", "Branch", "Trigger", "Duration"])
		await expect.element(page.getByRole("option", { name, exact: true })).toBeVisible();
	await page.getByRole("option", { name: "Branch", exact: true }).click();
	await expect.element(table.getByRole("columnheader", { name: "Branch", exact: true })).toBeVisible();
	await expect.element(table.getByRole("row").filter({ hasText: "web" })).toMatchTextContent("main");
});

test("View all carries the kinds, the tab and the picked half hour", async () => {
	const api = activityApi([ActivityKind.DEPLOYMENT, ActivityKind.BUILD]);
	api.on(ActivityService, {
		queryActivityBuckets: () => ({
			buckets: deploymentBuckets([45, [ActivityState.FAILED, 1]]),
		}),
	});
	const { router } = await setup("dashboard", desktop, api);
	const chart = page.getByRole("group", { name: "Activity per half hour" });
	await expect.poll(() => chart.element().querySelector(".recharts-bar-rectangle")).not.toBeNull();
	const { width, height } = chart.element().getBoundingClientRect();
	const position = { x: (width * 45.5) / 49, y: height - 24 };
	await chart.hover({ position });
	await expect.element(chart).toMatchTextContent("Failed deployments1");
	await chart.click({ position });
	await expect.element(activity().getByRole("button", { name: /^Show the whole day/ })).toBeVisible();
	await tabs()
		.getByRole("button", { name: /^Failed/ })
		.click();
	const day = api.requests(ActivityService, "queryActivityBuckets").find((r) => r.bucketCount === 49)!;
	const barMs = (Number(day.startTime!.seconds) + 45 * 1800) * 1000;
	await activity().getByRole("link", { name: "View all" }).click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/activity");
	const params = new URLSearchParams(router.state.location.search);
	expect(params.get("kinds")).toBe("deployments,builds");
	expect(params.get("tab")).toBe("failed");
	expect(params.get("at")).toBe(String(barMs));
	expect(params.get("env")).toBe("production");
});
