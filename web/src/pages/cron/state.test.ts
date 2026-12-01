import { describe, expect, test } from "bun:test";

import { ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import { cronBadge } from "./state";

describe("cronBadge", () => {
	test("shows the run state when it covers the health", () => {
		expect(cronBadge(ResourceStatus.DEGRADED, "failing")).toBe("run");
		expect(cronBadge(ResourceStatus.PAUSED, "paused")).toBe("run");
		expect(cronBadge(ResourceStatus.HEALTHY, "running")).toBe("run");
	});

	test("shows nothing when healthy and scheduled", () => {
		expect(cronBadge(ResourceStatus.HEALTHY, "scheduled")).toBe("none");
	});

	test("shows the health for problems the run state can't express", () => {
		expect(cronBadge(ResourceStatus.DEPLOYING, "scheduled")).toBe("health");
		expect(cronBadge(ResourceStatus.UNAVAILABLE, "failing")).toBe("health");
		expect(cronBadge(ResourceStatus.UNKNOWN, "running")).toBe("health");
		expect(cronBadge(undefined, "scheduled")).toBe("health");
	});
});
