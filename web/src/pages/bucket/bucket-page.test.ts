import { create } from "@bufbuild/protobuf";
import { EnvironmentStatusSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "bun:test";

import { dayLabel, failureMessage } from "./bucket-page";

const pref = { zone: "utc", clock: "24" } as const;

test("only a degraded or unavailable bucket has a failure message", () => {
	const status = (value: ResourceStatus) =>
		create(EnvironmentStatusSchema, { status: value, regions: [{ region: "r", message: "down" }] });
	expect(failureMessage(status(ResourceStatus.DEGRADED))).toBe("down");
	expect(failureMessage(status(ResourceStatus.UNAVAILABLE))).toBe("down");
	expect(failureMessage(status(ResourceStatus.HEALTHY))).toBeNull();
	expect(failureMessage(undefined)).toBeNull();
});

test("a day is Today within the current day and a date otherwise", () => {
	const now = Date.UTC(2026, 8, 2, 12);
	expect(dayLabel(now - 1000, now, pref)).toBe("Today");
	expect(dayLabel(Date.UTC(2026, 7, 20, 12), now, pref)).toBe("Aug 20, 2026");
	expect(dayLabel(undefined, now, pref)).toBe("—");
});
