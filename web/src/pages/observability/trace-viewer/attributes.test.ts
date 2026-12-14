import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { TraceSpanSchema } from "@gen/loco/observability/v1/observability_pb";
import { attributeGroups } from "@/lib/attribute-groups";
import { hasAttribute, spanAttributes } from "./attributes";

test("attribute tabs put loco resource fields under Loco and the rest under Telemetry", () => {
	const span = create(TraceSpanSchema, {
		spanAttributes: { "http.route": "/checkout" },
		resourceAttributes: {
			"loco.region": "west",
			"k8s.pod.name": "api-123",
			"container.id": "abc",
			"cloud.region": "west",
			"service.name": "api",
			"telemetry.sdk.name": "otel",
			"custom.version": "v1",
		},
		scopeName: "http",
		scopeVersion: "1",
	});
	const tabs = spanAttributes(span);
	expect(tabs.Attributes).toEqual([["http.route", "/checkout"]]);
	expect(tabs.Loco).toEqual([["loco.region", "west"]]);
	expect(tabs.Telemetry).toContainEqual(["custom.version", "v1"]);
	expect(tabs.Telemetry).toContainEqual(["k8s.pod.name", "api-123"]);
	expect(tabs.Telemetry).toContainEqual(["scope.version", "1"]);
	expect(Object.values(tabs).flat()).toHaveLength(10);
});

test("attribute groups follow namespaces in first-seen order and collect the rest under Other", () => {
	expect(
		attributeGroups([
			["rpc.system", "grpc"],
			["http.request.method", "POST"],
			["payment.attempt", "1"],
			["net.peer.name", "db"],
			["network.protocol.name", "http"],
			["http.response.status_code", "504"],
			["retries", "2"],
			["constructor", "factory"],
		]),
	).toEqual([
		["RPC", [["rpc.system", "grpc"]]],
		[
			"HTTP",
			[
				["http.request.method", "POST"],
				["http.response.status_code", "504"],
			],
		],
		[
			"Other",
			[
				["payment.attempt", "1"],
				["retries", "2"],
				["constructor", "factory"],
			],
		],
		[
			"Network",
			[
				["net.peer.name", "db"],
				["network.protocol.name", "http"],
			],
		],
	]);
});

test("an attribute is only found under the name the span carries, not under Object.prototype names", () => {
	const span = create(TraceSpanSchema, {
		spanAttributes: { "http.route": "/checkout" },
		resourceAttributes: { "service.name": "api", constructor: "mine" },
	});
	expect(hasAttribute(span, "http.route")).toBe(true);
	expect(hasAttribute(span, "service.name")).toBe(true);
	expect(hasAttribute(span, "constructor")).toBe(true);
	for (const key of ["toString", "hasOwnProperty", "__proto__"]) expect(hasAttribute(span, key)).toBe(false);
});
