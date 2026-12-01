import { describe, expect, test } from "bun:test";

import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import { cronBadge } from "./state";

describe("cronBadge", () => {
	test("shows the run state when it says what the health says", () => {
		expect(cronBadge(ResourceStatus.DEGRADED, "failing")).toBe("run");
		expect(cronBadge(ResourceStatus.PAUSED, "paused")).toBe("run");
		expect(cronBadge(ResourceStatus.HEALTHY, "running")).toBe("run");
		expect(cronBadge(ResourceStatus.HEALTHY, "failing")).toBe("run");
	});

	test("shows nothing when healthy and scheduled", () => {
		expect(cronBadge(ResourceStatus.HEALTHY, "scheduled")).toBe("none");
	});

	test("shows the health when the run state does not say it", () => {
		expect(cronBadge(ResourceStatus.DEGRADED, "scheduled")).toBe("health");
		expect(cronBadge(ResourceStatus.DEGRADED, "running")).toBe("health");
		expect(cronBadge(ResourceStatus.PAUSED, "scheduled")).toBe("health");
		expect(cronBadge(ResourceStatus.PAUSED, "running")).toBe("health");
		expect(cronBadge(ResourceStatus.DEPLOYING, "scheduled")).toBe("health");
		expect(cronBadge(ResourceStatus.UNAVAILABLE, "failing")).toBe("health");
		expect(cronBadge(ResourceStatus.UNKNOWN, "running")).toBe("health");
		expect(cronBadge(undefined, "scheduled")).toBe("health");
	});
});
