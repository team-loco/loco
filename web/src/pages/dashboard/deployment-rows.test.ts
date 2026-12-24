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
		expect(state(DeploymentStatus.CANCELED)).toBe("other");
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
		const bars = activityBars([bucket], 0);
		expect(bars).toHaveLength(ACTIVITY_BARS);
		expect(bars[2]).toEqual({ startMs: 2 * HALF_HOUR_MS, failed: 2, progress: 1, rest: 3 });
		expect(bars[3]).toEqual({ startMs: 3 * HALF_HOUR_MS, failed: 0, progress: 0, rest: 0 });
	});
});
