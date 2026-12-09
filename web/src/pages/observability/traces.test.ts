import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { TraceSpanSchema } from "@gen/loco/observability/v1/observability_pb";
import {
	durationLabel,
	spanDiagnostics,
	spanLinkSearch,
	spansMayArrive,
	spanStatus,
	spanTree,
	summarizeTraces,
	uniqueSpans,
} from "./traces";

const span = (id: string, parent = "", nanos = 0) =>
	create(TraceSpanSchema, {
		traceId: "trace",
		spanId: id,
		parentSpanId: parent,
		startTime: { seconds: 1_800_000_000n, nanos },
		durationNanos: 100n,
	});

describe("trace timing and hierarchy", () => {
	test("labels durations like 621ms, 5.0s and 8.1ms", () => {
		expect(durationLabel(0n)).toBe("0ms");
		expect(durationLabel(621_400_000n)).toBe("621ms");
		expect(durationLabel(5_012_000_000n)).toBe("5.0s");
		expect(durationLabel(8_140_000n)).toBe("8.1ms");
		expect(durationLabel(450_000n)).toBe("450µs");
	});
	test("opens a linked span with its trace and keeps other query parameters", () => {
		const traceId = "0102030405060708090a0b0c0d0e0f10";
		const params = new URLSearchParams(
			spanLinkSearch("?env=staging&q=payment&trace=old&span=old", traceId, "fffefdfcfbfaf9f8") ?? "",
		);
		expect(params.get("trace")).toBe(traceId);
		expect(params.get("span")).toBe("fffefdfcfbfaf9f8");
		expect(params.get("env")).toBe("staging");
		expect(params.get("q")).toBe("payment");
		expect(spanLinkSearch("", "", "fffefdfcfbfaf9f8")).toBeNull();
		expect(spanLinkSearch("", traceId, "")).toBeNull();
	});
	test("retains nanosecond offsets at epoch timestamps beyond safe integers", () => {
		const root = span("root");
		const child = span("child", "root", 25);
		const trace = summarizeTraces([child, root])[0];
		expect(trace?.duration).toBe(125n);
		expect(durationLabel(25n)).toBe("25ns");
		expect(durationLabel(1_500_000n)).toBe("1.5ms");
	});
	test("builds a stable parent-first tree even when child arrives first and parent starts later", () => {
		const rows = spanTree([span("child", "root"), span("root", "", 20), span("missing", "unavailable", 30)]);
		expect(rows.map((row) => [row.span.spanId, row.depth])).toEqual([
			["root", 0],
			["child", 1],
			["missing", 0],
		]);
	});
	test("cycles and self references terminate and remain inspectable", () => {
		const rows = spanTree([span("a", "b"), span("b", "a"), span("self", "self")]);
		expect(rows).toHaveLength(3);
		expect(new Set(rows.map((row) => row.span.spanId)).size).toBe(3);
	});
	test("deduplicates across pages without conflating different traces", () => {
		const first = span("shared");
		const other = create(TraceSpanSchema, { ...span("shared"), traceId: "other" });
		expect(uniqueSpans([first, first, other])).toHaveLength(2);
		expect(summarizeTraces([first, first, other])).toHaveLength(2);
	});
	test("duration includes children that outlive root and reports errors across services", () => {
		const root = span("root");
		const child = create(TraceSpanSchema, {
			...span("child", "root", 50),
			durationNanos: 200n,
			serviceName: "cart",
			statusCode: "Error",
		});
		const trace = summarizeTraces([root, child])[0];
		expect(trace?.duration).toBe(250n);
		expect(trace?.errors).toBe(1);
		expect(trace?.services).toBe(2);
	});
});

test("reads every OTel status spelling as Error, OK or Unset", () => {
	const status = (statusCode: string) => spanStatus(create(TraceSpanSchema, { statusCode }));
	expect(["Error", "STATUS_CODE_ERROR", "2"].map(status)).toEqual(["Error", "Error", "Error"]);
	expect(["Ok", "STATUS_CODE_OK", "1"].map(status)).toEqual(["OK", "OK", "OK"]);
	expect(["Unset", "STATUS_CODE_UNSET", "0", ""].map(status)).toEqual(["Unset", "Unset", "Unset", "Unset"]);
});

test("spans may still arrive for 30s after a trace ends, or 2 minutes while a parent is missing", () => {
	const end = 1_800_000_000_000 + 100 / 1_000_000;
	const whole = [span("a"), span("b", "a")];
	const orphan = [span("a"), span("c", "missing")];
	expect(spansMayArrive(whole, end + 29_000)).toBe(true);
	expect(spansMayArrive(whole, end + 31_000)).toBe(false);
	expect(spansMayArrive(orphan, end + 90_000)).toBe(true);
	expect(spansMayArrive(orphan, end + 121_000)).toBe(false);
	expect(spansMayArrive([], end)).toBe(false);
});

test("shows the HTTP response when an upstream error has no status message", () => {
	const upstream = create(TraceSpanSchema, {
		kind: "Client",
		statusCode: "Error",
		spanAttributes: { "http.response.status_code": "401" },
	});
	expect(spanDiagnostics(upstream)).toEqual(["Upstream service responded with HTTP status code 401."]);
	expect(spanDiagnostics(create(TraceSpanSchema, { spanAttributes: { "http.response.status_code": "503" } }))).toEqual([
		"Request completed with HTTP status code 503.",
	]);
});

test("shows the producer's cancellation cause and exception without repeating their shorter status", () => {
	const canceled = create(TraceSpanSchema, {
		statusCode: "Error",
		statusMessage: "context canceled\ncontext canceled",
		spanAttributes: { "context.cause": "HTTP request ended: context canceled" },
		events: [
			{
				name: "exception",
				attributes: { "exception.message": "context canceled\ncontext canceled: HTTP request ended: context canceled" },
			},
		],
	});
	expect(spanDiagnostics(canceled)).toEqual([
		"context canceled\ncontext canceled: HTTP request ended: context canceled",
	]);
	expect(canceled.statusMessage).toBe("context canceled\ncontext canceled");
	expect(spanDiagnostics(create(TraceSpanSchema))).toEqual([]);
});
