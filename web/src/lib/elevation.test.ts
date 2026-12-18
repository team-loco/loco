import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { SystemElevationSchema } from "@gen/loco/admin/v1/admin_pb";
import { describe, expect, test } from "bun:test";

import { elevationRemainingMs } from "./elevation";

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
