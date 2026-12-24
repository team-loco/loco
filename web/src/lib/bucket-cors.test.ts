import { create } from "@bufbuild/protobuf";
import { BucketCorsRuleSchema } from "@gen/loco/deployment/v1/bucket_pb";
import { expect, test } from "bun:test";

import { corsDraft, corsProblems, corsToSpec, corsValid, type CorsDraft } from "./bucket-cors";

const draft: CorsDraft = {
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
	expect(corsToSpec([corsDraft(stored)])).toEqual([stored]);
});

test("each field the API would refuse is named", () => {
	for (const origins of ["", "app.example.com", "https://app.example.com/upload", "https://*.*.example.com"])
		expect(Object.keys(corsProblems({ ...draft, origins }))).toEqual(["origins"]);
	expect(Object.keys(corsProblems({ ...draft, methods: [] }))).toEqual(["methods"]);
	expect(Object.keys(corsProblems({ ...draft, requestHeaders: "x-amz-*" }))).toEqual(["requestHeaders"]);
	expect(Object.keys(corsProblems({ ...draft, exposedHeaders: "*" }))).toEqual(["exposedHeaders"]);
	expect(Object.keys(corsProblems({ ...draft, maxAge: "86401" }))).toEqual(["maxAge"]);
	expect(corsValid([draft, { ...draft, origins: "*" }])).toBe(true);
});
