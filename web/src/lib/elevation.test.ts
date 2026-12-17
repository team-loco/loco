import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { SystemElevationSchema } from "@gen/loco/admin/v1/admin_pb";
import { describe, expect, test } from "bun:test";

import { elevationRemainingMs, elevationRequired } from "./elevation";

describe("elevationRemainingMs", () => {
	const elevation = create(SystemElevationSchema, { endsAt: timestampFromMs(10_000) });

	test("counts down to the end", () => {
		expect(elevationRemainingMs(elevation, 4_000)).toBe(6_000);
	});

	test("is zero once the elevation has ended", () => {
		expect(elevationRemainingMs(elevation, 10_000)).toBe(0);
		expect(elevationRemainingMs(elevation, 20_000)).toBe(0);
	});

	test("is zero without an elevation", () => {
		expect(elevationRemainingMs(undefined, 0)).toBe(0);
	});
});

describe("elevationRequired", () => {
	const refusal = (reason: string) =>
		new ConnectError("permission denied", Code.PermissionDenied, undefined, [
			{ desc: ErrorInfoSchema, value: create(ErrorInfoSchema, { reason, domain: "loco.admin" }) },
		]);

	test("is true for a refusal an elevation lifts", () => {
		expect(elevationRequired(refusal("ELEVATION_REQUIRED"))).toBe(true);
	});

	test("is false for any other refusal", () => {
		expect(elevationRequired(refusal("OTHER"))).toBe(false);
		expect(elevationRequired(new ConnectError("permission denied", Code.PermissionDenied))).toBe(false);
		expect(elevationRequired(new Error("network"))).toBe(false);
	});
});
