import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ActivityKind, ActivityService, ActivityState } from "@gen/loco/activity/v1/activity_pb";
import { BuildStatus } from "@gen/loco/build/v1/build_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, deploymentBuckets, setup } from "./dashboard-fixture";

const HALF_HOUR = 1_800_000;
const DAY = 86_400_000;

const buildEvent = (n: number) => ({
	at: timestampFromMs(Date.now() - n * 60_000),
	state: ActivityState.SUCCEEDED,
	detail: {
		case: "build" as const,
		value: {
			id: `build-${String(n).padStart(8, "0")}`,
			resourceId: "res-web",
			resourceName: `web-${String(n)}`,
			status: BuildStatus.SUCCEEDED,
			createdAt: timestampFromMs(Date.now() - n * 60_000),
		},
	},
});

function pagedApi() {
	return dashboardApi().on(ActivityService, {
		listActivity: (request) =>
			request.pageToken === "second"
				? { events: [buildEvent(40), buildEvent(41)], totalCount: 4 }
				: { events: [buildEvent(1), buildEvent(2)], nextPageToken: "second", totalCount: 4 },
		queryActivityBuckets: () => ({
			buckets: [
				{
					index: 3,
					counts: [
						{ kind: ActivityKind.BUILD, state: ActivityState.SUCCEEDED, count: 3 },
						{ kind: ActivityKind.BUILD, state: ActivityState.FAILED, count: 1 },
					],
				},
			],
		}),
	});
}

const view = () => page.getByRole("table", { name: "Activity", exact: true });
const tabs = () => page.getByRole("group", { name: "Filter activity by status" });
const kinds = () => page.getByRole("group", { name: "Kinds shown" });

test("the page lists every kind of the last day, newest first, with counts from the buckets", async () => {
	const api = pagedApi();
	await setup("activity", [1280, 900], api);
	await expect.element(view().getByRole("link", { name: "web-1", exact: true })).toBeVisible();
	const request = api.requests(ActivityService, "listActivity")[0]!;
	expect(request.kinds).toEqual([ActivityKind.DEPLOYMENT, ActivityKind.BUILD, ActivityKind.JOB_RUN]);
	expect(request.states).toEqual([]);
	expect(Number(request.endTime!.seconds - request.startTime!.seconds) * 1000).toBeLessThanOrEqual(DAY + 2 * HALF_HOUR);
	await expect.element(tabs().getByRole("button", { name: /^All/ })).toMatchTextContent("4");
	await expect.element(tabs().getByRole("button", { name: /^Failed/ })).toMatchTextContent("1");
});

test("the tabs and chips filter on the server and the pager reads the next page", async () => {
	const api = pagedApi();
	await setup("activity", [1280, 900], api);
	await expect.element(view().getByRole("link", { name: "web-1", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(view().getByRole("link", { name: "web-40", exact: true })).toBeVisible();
	await expect.element(view().getByRole("link", { name: "web-1", exact: true })).not.toBeInTheDocument();
	expect(api.requests(ActivityService, "listActivity").at(-1)!.pageToken).toBe("second");
	await tabs()
		.getByRole("button", { name: /^Failed/ })
		.click();
	await expect.poll(() => api.requests(ActivityService, "listActivity").at(-1)!.states).toEqual([ActivityState.FAILED]);
	expect(api.requests(ActivityService, "listActivity").at(-1)!.pageToken).toBe("");
	await kinds().getByRole("button", { name: "Deployments" }).click();
	await expect
		.poll(() => api.requests(ActivityService, "listActivity").at(-1)!.kinds)
		.toEqual([ActivityKind.BUILD, ActivityKind.JOB_RUN]);
	expect(new URLSearchParams(location.search).get("kinds")).toBe("builds,runs");
	expect(new URLSearchParams(location.search).get("tab")).toBe("failed");
});

test("a link from the widget opens on its kinds, its tab and its half hour", async () => {
	const api = pagedApi();
	const half = Math.floor(Date.now() / HALF_HOUR) * HALF_HOUR + HALF_HOUR;
	const at = half - 49 * HALF_HOUR + 3 * HALF_HOUR;
	await setup("activity", [1280, 900], api, `?env=production&kinds=builds&tab=failed&at=${String(at)}`);
	await expect.poll(() => api.requests(ActivityService, "listActivity").length).toBeGreaterThan(0);
	const request = api.requests(ActivityService, "listActivity").at(-1)!;
	expect(request.kinds).toEqual([ActivityKind.BUILD]);
	expect(request.states).toEqual([ActivityState.FAILED]);
	expect(Number(request.startTime!.seconds) * 1000).toBe(at);
	expect(Number(request.endTime!.seconds) * 1000).toBe(at + HALF_HOUR);
	await expect.element(tabs().getByRole("button", { name: /^Failed/ })).toMatchTextContent("1");
	await expect.element(tabs().getByRole("button", { name: /^Failed/ })).toHaveAttribute("aria-pressed", "true");
});

test("the time range is up to 30 days and the picked half hour belongs to the range it was picked in", async () => {
	const api = pagedApi().on(ActivityService, {
		queryActivityBuckets: () => ({ buckets: deploymentBuckets([3, [ActivityState.SUCCEEDED, 1]]) }),
	});
	const half = Math.floor(Date.now() / HALF_HOUR) * HALF_HOUR + HALF_HOUR;
	const at = half - 49 * HALF_HOUR + 3 * HALF_HOUR;
	await setup("activity", [1280, 900], api, `?env=production&at=${String(at)}`);
	await page.getByRole("group", { name: "Time range" }).getByRole("button", { name: "30d", exact: true }).click();
	await expect.poll(() => api.requests(ActivityService, "queryActivityBuckets").at(-1)!.bucketCount).toBe(48);
	const request = api.requests(ActivityService, "queryActivityBuckets").at(-1)!;
	const span = Number(request.endTime!.seconds - request.startTime!.seconds);
	expect(span).toBeLessThanOrEqual(30 * 86_400);
	await expect
		.poll(() => api.requests(ActivityService, "listActivity").at(-1)!.startTime!.seconds)
		.toBe(request.startTime!.seconds);
	expect(
		Number(
			api.requests(ActivityService, "listActivity").at(-1)!.endTime!.seconds -
				api.requests(ActivityService, "listActivity").at(-1)!.startTime!.seconds,
		),
	).toBe(span);
});

test("a failed count read shows one failure over the listed rows", async () => {
	const api = pagedApi().on(ActivityService, {
		queryActivityBuckets: () => {
			throw new ConnectError("counts are down", Code.Unavailable);
		},
	});
	await setup("activity", [1280, 900], api);
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t load activity");
	await expect.element(view().getByRole("link", { name: "web-1", exact: true })).toBeVisible();
	expect(page.getByRole("alert").elements()).toHaveLength(1);
});

test("a range with nothing in it says so", async () => {
	const api = dashboardApi().on(ActivityService, {
		listActivity: () => ({ events: [] }),
		queryActivityBuckets: () => ({ buckets: [] }),
	});
	await setup("activity", [1280, 900], api);
	await expect.element(page.getByText("No activity in this time range.")).toBeVisible();
});
