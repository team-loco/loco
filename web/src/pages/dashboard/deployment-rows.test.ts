import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import {
	DeploymentBucketSchema,
	DeploymentStatus,
	DeploymentStatusCountSchema,
} from "@gen/loco/deployment/v1/deployment_pb";

import {
	ACTIVITY_BARS,
	ALL_DEPLOYMENTS,
	HALF_HOUR_MS,
	activityBars,
	activityWindow,
	barHeight,
	shiftBuckets,
	deploymentCounts,
	deploymentState,
	filterStatuses,
} from "./deployment-rows";

function state(status: DeploymentStatus) {
	return deploymentState(status);
}

describe("deploymentState", () => {
	test("the reported phase determines whether a deployment is running or superseded", () => {
		expect(state(DeploymentStatus.RUNNING)).toBe("running");
		expect(state(DeploymentStatus.SUPERSEDED)).toBe("superseded");
		expect(state(DeploymentStatus.FAILED)).toBe("failed");
		expect(state(DeploymentStatus.BUILDING)).toBe("progress");
		expect(state(DeploymentStatus.CANCELED)).toBe("canceled");
	});

	test("a degraded deployment counts as failed", () => {
		expect(state(DeploymentStatus.DEGRADED)).toBe("failed");
	});
});

describe("filters", () => {
	test("each filter lists the statuses its state groups, and all lists every status", () => {
		expect(filterStatuses("progress")).toEqual([DeploymentStatus.BUILDING, DeploymentStatus.DEPLOYING]);
		expect(filterStatuses(ALL_DEPLOYMENTS)).toEqual([]);
	});

	test("counts each state from per-status counts", () => {
		const counts = deploymentCounts(
			[
				{ status: DeploymentStatus.RUNNING, count: 2 },
				{ status: DeploymentStatus.FAILED, count: 1 },
				{ status: DeploymentStatus.DEGRADED, count: 2 },
				{ status: DeploymentStatus.SUPERSEDED, count: 4 },
			].map((c) => create(DeploymentStatusCountSchema, c)),
		);
		expect(counts.get("running")).toBe(2);
		expect(counts.get("failed")).toBe(3);
		expect(counts.get("superseded")).toBe(4);
		expect(counts.get("progress")).toBeUndefined();
	});
});

describe("activity", () => {
	test("the window ends with the current half hour and covers the last 24 hours", () => {
		const now = Date.UTC(2026, 0, 2, 12, 10);
		const { startMs, endMs } = activityWindow(now);
		expect(endMs).toBe(Date.UTC(2026, 0, 2, 12, 30));
		expect(endMs - startMs).toBe(ACTIVITY_BARS * HALF_HOUR_MS);
		expect(now - startMs).toBeGreaterThanOrEqual(24 * 60 * 60_000);
	});

	test("every half hour has a bar that splits its deployments by status", () => {
		const bucket = create(DeploymentBucketSchema, {
			index: 2,
			deploymentCount: 6,
			statusCounts: [
				{ status: DeploymentStatus.FAILED, count: 1 },
				{ status: DeploymentStatus.DEGRADED, count: 1 },
				{ status: DeploymentStatus.DEPLOYING, count: 1 },
				{ status: DeploymentStatus.RUNNING, count: 3 },
			],
		});
		const bars = activityBars([bucket], 0, ALL_DEPLOYMENTS);
		expect(bars).toHaveLength(ACTIVITY_BARS);
		expect(bars[2]).toEqual({
			startMs: 2 * HALF_HOUR_MS,
			counts: new Map([
				["failed", 2],
				["progress", 1],
				["running", 3],
			]),
		});
		expect(bars[3]).toEqual({ startMs: 3 * HALF_HOUR_MS, counts: new Map() });
		expect(activityBars([bucket], 0, "failed")[2]!.counts).toEqual(new Map([["failed", 2]]));
	});

	test("a bar is as tall as the root of its total, split by count", () => {
		const bar = {
			startMs: 0,
			counts: new Map([
				["failed", 100],
				["running", 100],
			] as const),
		};
		expect(barHeight(bar, "failed")).toBeCloseTo(Math.sqrt(200) / 2);
		expect(barHeight(bar, "running")).toBeCloseTo(barHeight(bar, "failed"));
		expect(barHeight({ startMs: 0, counts: new Map() }, "failed")).toBe(0);
	});

	test("kept buckets stay on their half hour when the window moves on", () => {
		const statusCounts = [{ status: DeploymentStatus.RUNNING, count: 1 }];
		const buckets = [0, 48].map((index) => create(DeploymentBucketSchema, { index, statusCounts }));
		const before = activityBars(buckets, 0, ALL_DEPLOYMENTS);
		const after = activityBars(shiftBuckets(buckets, 1), HALF_HOUR_MS, ALL_DEPLOYMENTS);
		expect(after.find((bar) => bar.counts.size > 0)).toEqual(before[48]);
		expect(after.filter((bar) => bar.counts.size > 0)).toHaveLength(1);
	});
});
