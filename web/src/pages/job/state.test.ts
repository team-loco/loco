import { describe, expect, test } from "bun:test";

import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import { jobBadge } from "./state";

describe("jobBadge", () => {
	test("shows the run state when it says what the health says", () => {
		expect(jobBadge(ResourceStatus.DEGRADED, "failing")).toBe("run");
		expect(jobBadge(ResourceStatus.PAUSED, "paused")).toBe("run");
		expect(jobBadge(ResourceStatus.HEALTHY, "running")).toBe("run");
		expect(jobBadge(ResourceStatus.HEALTHY, "failing")).toBe("run");
	});

	test("shows nothing when healthy and scheduled", () => {
		expect(jobBadge(ResourceStatus.HEALTHY, "scheduled")).toBe("none");
	});

	test("shows the health when the run state does not say it", () => {
		expect(jobBadge(ResourceStatus.DEGRADED, "scheduled")).toBe("health");
		expect(jobBadge(ResourceStatus.DEGRADED, "running")).toBe("health");
		expect(jobBadge(ResourceStatus.PAUSED, "scheduled")).toBe("health");
		expect(jobBadge(ResourceStatus.PAUSED, "running")).toBe("health");
		expect(jobBadge(ResourceStatus.DEPLOYING, "scheduled")).toBe("health");
		expect(jobBadge(ResourceStatus.UNAVAILABLE, "failing")).toBe("health");
		expect(jobBadge(ResourceStatus.UNKNOWN, "running")).toBe("health");
		expect(jobBadge(undefined, "scheduled")).toBe("health");
	});
});
