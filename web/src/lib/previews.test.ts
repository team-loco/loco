import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { EnvironmentKind, EnvironmentSchema } from "@gen/loco/environment/v1/environment_pb";
import { PreviewSchema } from "@gen/loco/preview/v1/preview_pb";

import { extendHours, previewSource, standardEnvironments } from "./previews";

describe("standardEnvironments", () => {
	test("leaves out previews", () => {
		const production = create(EnvironmentSchema, { slug: "production", kind: EnvironmentKind.STANDARD });
		const preview = create(EnvironmentSchema, { slug: "pr-7", kind: EnvironmentKind.PREVIEW });
		expect(standardEnvironments([production, preview])).toEqual([production]);
	});
});

describe("previewSource", () => {
	test("names a pull request by repository and number", () => {
		expect(previewSource(create(PreviewSchema, { repository: "acme/web", ref: "feature", pullRequest: 7 }))).toBe(
			"acme/web #7",
		);
	});
	test("names a CLI preview by its ref", () => {
		expect(previewSource(create(PreviewSchema, { ref: "feature/checkout" }))).toBe("feature/checkout");
	});
});

describe("extendHours", () => {
	const hour = 3_600_000;
	test("adds a day past the current expiry, rounding the time left up", () => {
		expect(extendHours(6.5 * hour, 0)).toBe(31);
	});
	test("counts a day from now when the preview has expired", () => {
		expect(extendHours(-hour, 0)).toBe(24);
	});
	test("stops at the API's 720 hour limit", () => {
		expect(extendHours(1000 * hour, 0)).toBe(720);
	});
});
