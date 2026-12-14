import { create } from "@bufbuild/protobuf";
import { EnvironmentStatusSchema, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "bun:test";

import { dayLabel, failureMessage, s3Endpoint } from "./bucket-page";

const pref = { zone: "utc", clock: "24" } as const;

test("the endpoint is the S3_ENDPOINT output, else the bucket's address without its name", () => {
	const outputs = [{ key: "S3_ENDPOINT", value: "https://s3.us-ca-1.example.test" }];
	expect(s3Endpoint(outputs, "uploads-3fa1.s3.us-ca-1.example.test")).toBe("https://s3.us-ca-1.example.test");
	expect(s3Endpoint([], "uploads-3fa1.s3.us-ca-1.example.test")).toBe("https://s3.us-ca-1.example.test");
	expect(s3Endpoint([{ key: "S3_ENDPOINT", value: "" }], null)).toBeNull();
});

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
