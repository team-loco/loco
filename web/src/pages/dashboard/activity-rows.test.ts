import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import {
	ActivityBucketSchema,
	ActivityEventSchema,
	ActivityKind,
	ActivityState,
} from "@gen/loco/activity/v1/activity_pb";
import { BuildSchema } from "@gen/loco/build/v1/build_pb";
import { DeploymentSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunSchema } from "@gen/loco/deployment/v1/job_pb";

import { activityHref, activityPath } from "./activity-links";
import {
	ACTIVITY_KINDS,
	HALF_HOUR_MS,
	activityBars,
	activityTitle,
	activityWindow,
	barHeights,
	barSeries,
	keptBuckets,
	pickedBuckets,
	plainRows,
	rolloutActivityRows,
	shiftBuckets,
	shownKinds,
	tabCounts,
	windowLabels,
} from "./activity-rows";

const DEPLOYMENT = ACTIVITY_KINDS[0]!;
const BUILD = ACTIVITY_KINDS[1]!;
const RUN = ACTIVITY_KINDS[2]!;

const bucket = (index: number, ...counts: [ActivityKind, ActivityState, number][]) =>
	create(ActivityBucketSchema, { index, counts: counts.map(([kind, state, count]) => ({ kind, state, count })) });

describe("window", () => {
	test("a day ends with the current half hour and holds 49 half hours", () => {
		const now = Date.UTC(2026, 0, 2, 12, 10);
		const window = activityWindow(now);
		expect(window.endMs).toBe(Date.UTC(2026, 0, 2, 12, 30));
		expect(window.bucketMs).toBe(HALF_HOUR_MS);
		expect(window.count).toBe(49);
		expect(window.endMs - window.startMs).toBe(49 * HALF_HOUR_MS);
		expect(now - window.startMs).toBeGreaterThanOrEqual(24 * 60 * 60_000);
	});

	test("a window never spans more than the 30 days the API reads", () => {
		const day = 86_400_000;
		for (const days of [1, 7, 30]) {
			const window = activityWindow(Date.UTC(2026, 0, 2, 12, 10), days * day);
			expect(window.endMs - window.startMs).toBeLessThanOrEqual(30 * day);
			expect(window.endMs).toBeGreaterThan(Date.UTC(2026, 0, 2, 12, 10));
			expect(window.startMs).toBeLessThan(Date.UTC(2026, 0, 2, 12, 10) - days * day + window.bucketMs);
		}
		expect(activityWindow(0, 30 * day).count).toBe(48);
	});

	test("a refetch keeps the previous counts renumbered for the new window, and drops counts of other kinds or sizes", () => {
		const now = Date.UTC(2026, 0, 2, 12, 10);
		const before = activityWindow(now);
		const after = activityWindow(now + HALF_HOUR_MS);
		const kinds = [ActivityKind.DEPLOYMENT];
		const previous = { buckets: [bucket(0, [ActivityKind.DEPLOYMENT, ActivityState.FAILED, 1]), bucket(48)] };
		const meta = keptBuckets(before, kinds).meta;
		expect(
			keptBuckets(after, kinds)
				.placeholderData(previous, { meta })
				?.buckets.map((b) => b.index),
		).toEqual([47]);
		expect(keptBuckets(after, [ActivityKind.BUILD]).placeholderData(previous, { meta })).toBeUndefined();
		expect(keptBuckets(activityWindow(now, 7 * 86_400_000), kinds).placeholderData(previous, { meta })).toBeUndefined();
	});

	test("labels say how long ago the window began", () => {
		expect(windowLabels(86_400_000)).toEqual(["24h ago", "12h ago", "now"]);
		expect(windowLabels(7 * 86_400_000)[0]).toBe("7d ago");
	});
});

describe("kinds", () => {
	test("a widget that names no kind known here shows deployments", () => {
		expect(shownKinds([]).map((k) => k.key)).toEqual(["deployments"]);
		expect(shownKinds([ActivityKind.JOB_RUN, ActivityKind.BUILD]).map((k) => k.key)).toEqual(["builds", "runs"]);
		expect(shownKinds([ActivityKind.UNSPECIFIED]).map((k) => k.key)).toEqual(["deployments"]);
	});

	test("the title is Deployments only while deployments alone are shown", () => {
		expect(activityTitle([DEPLOYMENT])).toBe("Deployments");
		expect(activityTitle([DEPLOYMENT, BUILD])).toBe("Activity");
		expect(activityTitle([BUILD])).toBe("Activity");
	});
});

describe("tab counts", () => {
	test("each tab sums its state and All sums every state", () => {
		const counts = tabCounts([
			bucket(
				0,
				[ActivityKind.DEPLOYMENT, ActivityState.SUCCEEDED, 4],
				[ActivityKind.BUILD, ActivityState.FAILED, 2],
				[ActivityKind.DEPLOYMENT, ActivityState.OTHER, 5],
			),
			bucket(7, [ActivityKind.JOB_RUN, ActivityState.IN_PROGRESS, 1], [ActivityKind.BUILD, ActivityState.SUCCEEDED, 3]),
		]);
		expect(counts).toEqual({ all: 15, progress: 1, succeeded: 7, failed: 2 });
	});

	test("a picked bar counts only its own bucket", () => {
		const window = activityWindow(Date.UTC(2026, 0, 2, 12, 10));
		const buckets = [bucket(3), bucket(4)];
		expect(pickedBuckets(buckets, window, window.startMs + 4 * HALF_HOUR_MS).map((b) => b.index)).toEqual([4]);
		expect(pickedBuckets(buckets, window, null)).toHaveLength(2);
	});
});

describe("bars", () => {
	const window = { startMs: 0, endMs: 49 * HALF_HOUR_MS, bucketMs: HALF_HOUR_MS, count: 49 };

	test("one kind stacks by state: failed, in progress and the rest", () => {
		expect(barSeries([DEPLOYMENT]).map((s) => s.key)).toEqual(["rest", "progress", "failed"]);
		const bars = activityBars(
			[
				bucket(
					2,
					[ActivityKind.DEPLOYMENT, ActivityState.FAILED, 2],
					[ActivityKind.DEPLOYMENT, ActivityState.IN_PROGRESS, 1],
					[ActivityKind.DEPLOYMENT, ActivityState.SUCCEEDED, 2],
					[ActivityKind.DEPLOYMENT, ActivityState.OTHER, 1],
				),
			],
			window,
			[DEPLOYMENT],
		);
		expect(bars).toHaveLength(49);
		expect(bars[2]).toEqual({ startMs: 2 * HALF_HOUR_MS, counts: { failed: 2, progress: 1, rest: 3 } });
		expect(bars[3]).toEqual({ startMs: 3 * HALF_HOUR_MS, counts: {} });
	});

	test("several kinds stack canceled and missed events in grey, then by kind with failures marked apart", () => {
		const kinds = [DEPLOYMENT, BUILD, RUN];
		expect(barSeries(kinds).map((s) => s.key)).toEqual([
			"rest",
			"deployments",
			"deployments:failed",
			"builds",
			"builds:failed",
			"runs",
			"runs:failed",
		]);
		const [bar] = activityBars(
			[
				bucket(
					0,
					[ActivityKind.DEPLOYMENT, ActivityState.SUCCEEDED, 2],
					[ActivityKind.BUILD, ActivityState.FAILED, 1],
					[ActivityKind.BUILD, ActivityState.IN_PROGRESS, 1],
					[ActivityKind.JOB_RUN, ActivityState.OTHER, 3],
				),
			],
			window,
			kinds,
		);
		expect(bar!.counts).toEqual({ deployments: 2, "builds:failed": 1, builds: 1, rest: 3 });
	});

	test("a bar is as tall as the root of its total, split by count", () => {
		const heights = barHeights({ startMs: 0, counts: { failed: 100, rest: 100 } });
		expect(heights["failed"]).toBeCloseTo(Math.sqrt(200) / 2);
		expect(heights["rest"]).toBeCloseTo(heights["failed"]!);
		expect(barHeights({ startMs: 0, counts: {} })).toEqual({});
	});

	test("kept buckets stay on their half hour when the window moves on", () => {
		const buckets = [0, 48].map((index) => bucket(index, [ActivityKind.DEPLOYMENT, ActivityState.SUCCEEDED, 1]));
		const before = activityBars(buckets, window, [DEPLOYMENT]);
		const after = activityBars(shiftBuckets(buckets, 1), { ...window, startMs: HALF_HOUR_MS }, [DEPLOYMENT]);
		expect(after.find((bar) => bar.counts["rest"] !== undefined)).toEqual(before[48]);
		expect(after.filter((bar) => bar.counts["rest"] !== undefined)).toHaveLength(1);
	});
});

describe("rows", () => {
	const at = (minutesAgo: number) => timestampFromMs(Date.UTC(2026, 0, 2, 12, 0) - minutesAgo * 60_000);
	const deploymentEvent = (name: string, minutesAgo: number) =>
		create(ActivityEventSchema, {
			at: at(minutesAgo),
			detail: {
				case: "deployment",
				value: create(DeploymentSchema, {
					id: `dep-${name}`,
					resourceId: `res-${name}`,
					resourceName: name,
					status: DeploymentStatus.RUNNING,
					createdAt: at(minutesAgo),
				}),
			},
		});
	const buildEvent = (id: string, minutesAgo: number) =>
		create(ActivityEventSchema, {
			at: at(minutesAgo),
			detail: { case: "build", value: create(BuildSchema, { id, resourceId: "res-b", createdAt: at(minutesAgo) }) },
		});
	const runEvent = (id: string, minutesAgo: number) =>
		create(ActivityEventSchema, {
			at: at(minutesAgo),
			detail: { case: "jobRun", value: create(JobRunSchema, { id, resourceId: "res-r" }) },
		});

	test("builds and runs sit among the deployments by time, one row each", () => {
		const rows = rolloutActivityRows(
			[deploymentEvent("api", 1), buildEvent("build-1", 2), runEvent("run-1", 3), deploymentEvent("web", 4)],
			false,
			10,
			null,
		);
		expect(rows.map((r) => `${r.kind}:${r.id}`)).toEqual([
			"deployment:dep-api",
			"build:build-1",
			"run:run-1",
			"deployment:dep-web",
		]);
	});

	test("only the newest rows are kept", () => {
		const rows = rolloutActivityRows([buildEvent("a", 1), buildEvent("b", 2), buildEvent("c", 3)], false, 2, null);
		expect(rows.map((r) => r.id)).toEqual(["a", "b"]);
	});
});

describe("links", () => {
	const place = { orgId: "org-1", workspaceId: "wks-1", envSlug: "production" };

	test("a deployment opens its resource, a build its builds, a run its job", () => {
		const rows = plainRows([
			create(ActivityEventSchema, { detail: { case: "deployment", value: { id: "d", resourceId: "res-1" } } }),
			create(ActivityEventSchema, { detail: { case: "build", value: { id: "b", resourceId: "res-2" } } }),
			create(ActivityEventSchema, { detail: { case: "jobRun", value: { id: "r", resourceId: "res-3" } } }),
		]);
		expect(rows.map((row) => activityHref(row, place))).toEqual([
			"/org/org-1/wks/wks-1/resource/res-1?env=production",
			"/org/org-1/wks/wks-1/resource/res-2?env=production&hist=builds&build=b",
			"/org/org-1/wks/wks-1/resource/res-3?env=production&run=r",
		]);
	});

	test("the Activity page link carries the kinds, the tab and the picked bar", () => {
		const url = new URL(
			activityPath("org-1", "wks-1", {
				env: "production",
				kinds: [DEPLOYMENT, RUN],
				tab: "failed",
				at: 1_767_355_800_000,
			}),
			"http://localhost",
		);
		expect(url.pathname).toBe("/org/org-1/wks/wks-1/activity");
		expect(url.searchParams.get("env")).toBe("production");
		expect(url.searchParams.get("kinds")).toBe("deployments,runs");
		expect(url.searchParams.get("tab")).toBe("failed");
		expect(url.searchParams.get("at")).toBe("1767355800000");
		expect(url.search).toBe("?env=production&kinds=deployments,runs&tab=failed&at=1767355800000");
	});

	test("a link without a picked bar or tab leaves them out", () => {
		const url = new URL(
			activityPath("org-1", "wks-1", { env: "production", kinds: [BUILD], tab: "all", at: null }),
			"http://localhost",
		);
		expect(url.searchParams.has("at")).toBe(false);
		expect(url.searchParams.has("tab")).toBe(false);
	});
});
