import { create } from "@bufbuild/protobuf";
import { BucketCorsRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { expect, test } from "bun:test";

import {
	corsDraft,
	corsMissesOrigin,
	corsProblems,
	corsToSpec,
	corsValid,
	sameCors,
	type CorsDraft,
} from "./bucket-cors";

const draft: CorsDraft = {
	id: "0",
	origins: "https://app.example.com",
	methods: ["GET", "PUT"],
	requestHeaders: "*",
	exposedHeaders: "ETag",
	maxAge: "3600",
};

test("copied addresses are sent as the origins a browser sends", () => {
	const [rule] = corsToSpec([{ ...draft, origins: "https://App.example.com/, http://localhost:*\nhttps://b.test" }]);
	expect(rule?.origins).toEqual(["https://app.example.com", "http://localhost:*", "https://b.test"]);
});

test("a cleared field is left for the API to fill, and zero seconds is kept", () => {
	const [cleared] = corsToSpec([{ ...draft, requestHeaders: " ", exposedHeaders: "", maxAge: "" }]);
	expect([cleared?.requestHeaders, cleared?.exposedHeaders, cleared?.maxAgeSeconds]).toEqual([[], [], undefined]);
	expect(corsToSpec([{ ...draft, maxAge: "0" }])[0]?.maxAgeSeconds).toBe(0);
});

test("a stored rule survives editing unchanged", () => {
	const stored = create(BucketCorsRuleSchema, {
		origins: ["https://*.example.com", "*"],
		methods: ["GET", "DELETE"],
		requestHeaders: ["content-type", "x-amz-date"],
		exposedHeaders: ["ETag"],
		maxAgeSeconds: 60,
	});
	expect(corsToSpec([corsDraft(stored, "0")])).toEqual([stored]);
	expect(sameCors([corsDraft(stored, "0")], [corsDraft(stored, "1")])).toBe(true);
	expect(sameCors([draft], [{ ...draft, origins: "*" }])).toBe(false);
});

test("each field the API would refuse is named", () => {
	for (const origins of ["", "app.example.com", "https://app.example.com/upload", "https://*.*.example.com"])
		expect(Object.keys(corsProblems({ ...draft, origins }))).toEqual(["origins"]);
	expect(Object.keys(corsProblems({ ...draft, methods: [] }))).toEqual(["methods"]);
	expect(Object.keys(corsProblems({ ...draft, requestHeaders: "x-amz-*" }))).toEqual(["requestHeaders"]);
	expect(Object.keys(corsProblems({ ...draft, exposedHeaders: "*" }))).toEqual(["exposedHeaders"]);
	expect(Object.keys(corsProblems({ ...draft, maxAge: "86401" }))).toEqual(["maxAge"]);
	expect(corsValid([draft, { ...draft, origins: "*" }])).toBe(true);
	expect(corsMissesOrigin([draft, { ...draft, origins: " , " }])).toBe(true);
	expect(corsMissesOrigin([draft])).toBe(false);
});

test("each list and origin stops at the API's limit", () => {
	const list = (count: number, entry: (i: number) => string) =>
		Array.from({ length: count }, (_, i) => entry(i)).join(", ");
	const origin = (i: number) => `https://a${i}.test`;
	const header = (i: number) => `x-header-${i}`;
	const long = (length: number) => "https://".padEnd(length, "a");
	const atLimits = {
		...draft,
		origins: list(20, origin),
		requestHeaders: list(20, header),
		exposedHeaders: list(20, header),
	};
	expect(corsProblems(atLimits)).toEqual({});
	expect(corsProblems({ ...draft, origins: long(255) })).toEqual({});
	expect(corsProblems({ ...draft, origins: long(256) }).origins).toBe("Use origins of at most 255 characters.");
	expect(corsProblems({ ...draft, origins: list(21, origin) }).origins).toBe("Enter at most 20 origins in one rule.");
	expect(corsProblems({ ...draft, requestHeaders: list(21, header) }).requestHeaders).toBe("Enter at most 20 headers.");
	expect(corsProblems({ ...draft, exposedHeaders: list(21, header) }).exposedHeaders).toBe("Enter at most 20 headers.");
});
