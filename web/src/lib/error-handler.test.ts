import { describe, expect, test } from "bun:test";
import { Code, ConnectError } from "@connectrpc/connect";

import { errorKind, getErrorDetail, getErrorMessage, requestId, type ErrorKind } from "./error-handler";

describe("errorKind", () => {
	const cases: [Code, ErrorKind | null][] = [
		[Code.Unavailable, "internal"],
		[Code.DeadlineExceeded, "internal"],
		[Code.Internal, "internal"],
		[Code.Unknown, "internal"],
		[Code.InvalidArgument, "internal"],
		[Code.PermissionDenied, "denied"],
		[Code.ResourceExhausted, "rate"],
		[Code.Unauthenticated, null],
	];
	for (const [code, kind] of cases) {
		test(`${Code[code]} shows ${String(kind)}`, () => {
			expect(errorKind(new ConnectError("failed", code))).toBe(kind);
		});
	}

	test("a fetch that got no response is unavailable", () => {
		expect(errorKind(ConnectError.from(new TypeError("Failed to fetch")))).toBe("unavailable");
	});

	test("an error from outside Connect is internal", () => {
		expect(errorKind(new Error("boom"))).toBe("internal");
	});
});

test("a public failure message stays readable alongside its request ID", () => {
	const error = new ConnectError("Telemetry storage has reached its memory limit", Code.Unavailable, {
		"x-loco-request-id": "failure-request",
	});
	expect(getErrorDetail(error)).toBe("Telemetry storage has reached its memory limit.");
	expect(getErrorMessage(error)).toBe("Telemetry storage has reached its memory limit. Request ID: failure-request");
	expect(requestId(error)).toBe("failure-request");
	const internal = new ConnectError("request failed", Code.Internal, { "x-loco-request-id": "failure-request" });
	expect(getErrorDetail(internal)).toBe("Request failed.");
	expect(getErrorMessage(internal)).toBe("Request failed. Request ID: failure-request");
	expect(requestId(internal)).toBe("failure-request");
});
