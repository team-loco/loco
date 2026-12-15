import { create } from "@bufbuild/protobuf";
import { EnvironmentStatusSchema, ProblemSeverity, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "bun:test";

import { bucketNotice, dayLabel } from "./bucket-page";

const pref = { zone: "utc", clock: "24" } as const;

test("a failing bucket shows its message as a failure and a healthy one only its warning", () => {
	const status = (value: ResourceStatus, problemSeverity = ProblemSeverity.UNSPECIFIED) =>
		create(EnvironmentStatusSchema, {
			status: value,
			regions: [{ region: "r", message: "down", detail: "why", problemSeverity }],
		});
	const failure = { tone: "bad" as const, message: "down", detail: "why" };
	expect(bucketNotice(status(ResourceStatus.DEGRADED))).toEqual(failure);
	expect(bucketNotice(status(ResourceStatus.UNAVAILABLE))).toEqual(failure);
	expect(bucketNotice(status(ResourceStatus.HEALTHY))).toBeNull();
	expect(bucketNotice(status(ResourceStatus.HEALTHY, ProblemSeverity.ERROR))).toBeNull();
	expect(bucketNotice(status(ResourceStatus.HEALTHY, ProblemSeverity.WARNING))).toEqual({ ...failure, tone: "warn" });
	expect(bucketNotice(undefined)).toBeNull();
});

test("a day is Today within the current day and a date otherwise", () => {
	const now = Date.UTC(2026, 8, 2, 12);
	expect(dayLabel(now - 1000, now, pref)).toBe("Today");
	expect(dayLabel(Date.UTC(2026, 7, 20, 12), now, pref)).toBe("Aug 20, 2026");
	expect(dayLabel(undefined, now, pref)).toBe("—");
});
