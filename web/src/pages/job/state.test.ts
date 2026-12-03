import { describe, expect, test } from "bun:test";

import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import { jobBadge, jobState } from "./state";

describe("jobBadge", () => {
	test("shows the run state when it says what the health says", () => {
		expect(jobBadge(ResourceStatus.DEGRADED, "failing", "@daily")).toBe("run");
		expect(jobBadge(ResourceStatus.PAUSED, "paused", "@daily")).toBe("run");
		expect(jobBadge(ResourceStatus.HEALTHY, "running", "@daily")).toBe("run");
		expect(jobBadge(ResourceStatus.HEALTHY, "failing", "@daily")).toBe("run");
	});

	test("shows nothing when healthy and scheduled", () => {
		expect(jobBadge(ResourceStatus.HEALTHY, "scheduled", "@daily")).toBe("none");
	});

	test("shows the health when the run state does not say it", () => {
		expect(jobBadge(ResourceStatus.DEGRADED, "scheduled", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.DEGRADED, "running", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.PAUSED, "scheduled", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.PAUSED, "running", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.DEPLOYING, "scheduled", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.UNAVAILABLE, "failing", "@daily")).toBe("health");
		expect(jobBadge(ResourceStatus.UNKNOWN, "running", "@daily")).toBe("health");
		expect(jobBadge(undefined, "scheduled", "@daily")).toBe("health");
	});
});

test("a manual Job has no paused schedule state", () => {
	expect(jobState(true, [], undefined, "")).toBe("manual");
	expect(jobBadge(ResourceStatus.PAUSED, "manual", "")).toBe("run");
	expect(jobBadge(ResourceStatus.PAUSED, "running", "")).toBe("run");
	expect(jobBadge(ResourceStatus.PAUSED, "failing", "")).toBe("run");
	expect(jobState(true, [], undefined, "0 3 * * *")).toBe("paused");
});
