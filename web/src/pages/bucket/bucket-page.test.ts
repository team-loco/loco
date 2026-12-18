import { create } from "@bufbuild/protobuf";
import { EnvironmentStatusSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "bun:test";

import { bucketNotice, dayLabel } from "./bucket-page";

const pref = { zone: "utc", clock: "24" } as const;

test("only a degraded or unavailable bucket shows its failing region's message", () => {
	const status = (value: ResourceStatus) =>
		create(EnvironmentStatusSchema, {
			status: value,
			regions: [{ region: "r", status: value, message: "down", detail: "why" }],
		});
	const failure = { message: "down", detail: "why" };
	expect(bucketNotice(status(ResourceStatus.DEGRADED))).toEqual(failure);
	expect(bucketNotice(status(ResourceStatus.UNAVAILABLE))).toEqual(failure);
	expect(bucketNotice(status(ResourceStatus.HEALTHY))).toBeNull();
	expect(bucketNotice(undefined)).toBeNull();
});

test("a multi-region bucket shows the failing region, not a healthy one's message", () => {
	const healthy = { region: "a", status: ResourceStatus.HEALTHY, message: "fine", detail: "" };
	const down = { region: "b", status: ResourceStatus.UNAVAILABLE, message: "down", detail: "" };
	const environment = create(EnvironmentStatusSchema, { status: ResourceStatus.DEGRADED, regions: [healthy, down] });
	expect(bucketNotice(environment)).toEqual({ message: "down", detail: "" });
});

test("a day is Today within the current day and a date otherwise", () => {
	const now = Date.UTC(2026, 8, 2, 12);
	expect(dayLabel(now - 1000, now, pref)).toBe("Today");
	expect(dayLabel(Date.UTC(2026, 7, 20, 12), now, pref)).toBe("Aug 20, 2026");
	expect(dayLabel(undefined, now, pref)).toBe("—");
});
